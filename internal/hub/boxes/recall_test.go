package boxes

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// A new hub reads what each agent did last from the end of its session's file:
// the host's on this computer, a box's through the box.
func TestRecall(t *testing.T) {
	f := newTalkers(t)
	box := f.made
	want := map[string]adapter.Activity{}
	when := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for i, at := range []string{launch.HostID, box, launch.HostID} {
		a := f.owner(t, at, fmt.Sprint("a", i))
		var session string
		check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", a.Agent).Scan(&session))
		if i == 2 {
			continue // one with no file yet
		}
		said := fmt.Sprintf("Done with %d.", i)
		// The last words stand behind more than one read takes at first.
		rows := []string{
			`{"type":"user","timestamp":"2026-12-20T09:00:00Z","message":{"role":"user","content":"go"},"promptSource":"typed"}`,
			`{"type":"assistant","timestamp":"2026-12-20T09:59:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"Edit","input":{"file_path":"/tmp/docs/a.md","old_string":"a","new_string":"b"}}]}}`,
			`{"type":"user","timestamp":"2026-12-20T09:59:30Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"` + strings.Repeat("x", 2<<20) + `"}]}}`,
			`{"type":"assistant","timestamp":"2026-12-20T10:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"` + said + `\nMore."}]}}`,
		}
		if i == 1 {
			rows = []string{rows[0], rows[1], rows[3]}
		}
		file := filepath.Join(f.s.Home, ".claude/projects/-tmp", session+".jsonl")
		check(t, os.MkdirAll(filepath.Dir(file), 0700))
		check(t, os.WriteFile(file, []byte(strings.Join(rows, "\n")+"\n"), 0600))
		want[a.Agent] = adapter.Activity{Reply: said}
		if i == 1 {
			want[a.Agent] = adapter.Activity{Reply: said, Step: "Edit docs/a.md"}
		}
	}
	got := map[string]adapter.Activity{}
	var mu sync.Mutex
	f.m.recall(func(a AgentRun, what adapter.Activity, at int64, _ map[string]int64) {
		mu.Lock()
		defer mu.Unlock()
		if at != when.UnixMilli() {
			t.Error(a.Agent, at)
		}
		got[a.Agent] = what
	})
	for agent, w := range want {
		if got[agent] != w {
			t.Errorf("%s: %+v, want %+v", agent, got[agent], w)
		}
	}
	if len(got) != len(want) {
		t.Error(got)
	}
}

// stopProcess stops pid and says whether it's stopped. A process that is
// ending takes the signal without an error, and ends all the same.
func stopProcess(pid int) bool {
	if syscall.Kill(pid, syscall.SIGSTOP) != nil {
		return false
	}
	for {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		// The state comes after the name, which is in brackets.
		_, rest, _ := bytes.Cut(b, []byte(") "))
		switch {
		case err != nil || len(rest) == 0 || rest[0] == 'Z' || rest[0] == 'X':
			return false
		case rest[0] == 'T':
			return true
		}
		time.Sleep(time.Millisecond)
	}
}

func TestStopProcessEnded(t *testing.T) {
	cmd := exec.Command("/bin/true")
	check(t, cmd.Start())
	defer cmd.Wait()
	// Not waited for: it stays a zombie, which takes a signal.
	until(t, "the end", func() bool {
		b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", cmd.Process.Pid))
		return bytes.Contains(b, []byte(") Z "))
	})
	if stopProcess(cmd.Process.Pid) {
		t.Fatal("an ended process counts as stopped")
	}
}

// Anything in a box can stop the helper that reads there. That holds up no open
// conversation, and the agent is read again.
func TestRecallHungBox(t *testing.T) {
	f := newTalkers(t)
	boxed := f.owner(t, f.made, "boxed")
	host := f.owner(t, launch.HostID, "host")
	var session string // the box's in the end, which its helper is told
	for _, a := range []StartedAgent{host, boxed} {
		check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", a.Agent).Scan(&session))
		file := filepath.Join(f.s.Home, ".claude/projects/-tmp", session+".jsonl")
		// Folders for the helper to look through, or it has mostly ended before
		// it can be stopped.
		for i := range 3000 {
			check(t, os.MkdirAll(filepath.Join(filepath.Dir(filepath.Dir(file)), strconv.Itoa(i)), 0700))
		}
		check(t, os.MkdirAll(filepath.Dir(file), 0700))
		check(t, os.WriteFile(file, []byte(`{"type":"user","timestamp":"2026-12-20T09:00:00Z","message":{"role":"user","content":"go"},"promptSource":"typed"}`+"\n"), 0600))
	}
	var told sync.Map
	ended := make(chan struct{})
	stopped := make(chan int)
	go func() {
		for {
			all, _ := filepath.Glob("/proc/[0-9]*/cmdline")
			for _, p := range all {
				b, _ := os.ReadFile(p)
				if bytes.HasPrefix(b, []byte("/bin/bash\x00-c")) && bytes.Contains(b, []byte("noclip-range\x00")) && bytes.Contains(b, []byte(session)) {
					pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(p)))
					if stopProcess(pid) {
						stopped <- pid
						return
					}
				}
			}
			select {
			case <-ended:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	go func() {
		f.m.recall(func(a AgentRun, _ adapter.Activity, _ int64, _ map[string]int64) { told.Store(a.Box, true) })
		close(ended)
	}()
	var pid int
	select {
	case pid = <-stopped:
	case <-ended:
		t.Fatal("the helper ended before it could be stopped")
	}
	r, err := f.m.Converse(launch.HostID, host.Agent)
	check(t, err)
	defer r.Close()
	begun := time.Now()
	until(t, "the conversation", func() bool { return len(r.Next().Entries) > 0 })
	if took := time.Since(begun); took > slowRead+10*time.Second {
		t.Error("held up for ", took)
	}
	check(t, syscall.Kill(pid, syscall.SIGKILL))
	<-ended
	if _, ok := told.Load(f.made); !ok {
		t.Error("the box's agent wasn't read again")
	}
}

// When an agent asked, a question or for a plan's approval, is when its session's
// file has the tool call that asks. The records don't date it: a hub that only
// finds it as it is gives no time until the file has said.
func TestRecallAsked(t *testing.T) {
	for tool, input := range map[string]string{"AskUserQuestion": twoQuestions, "ExitPlanMode": `{"plan":"do it"}`} {
		t.Run(tool, func(t *testing.T) {
			f := newPlayers(t)
			f.play(t, "asks", opens, `{"type":"control_request","request_id":"`+requestID(1)+`","request":{"subtype":"can_use_tool",`+
				`"tool_name":"`+tool+`","tool_use_id":"toolu_1","requires_user_interaction":true,"input":`+strings.ReplaceAll(input, `\u`, `\\u`)+`}}`,
				"hear answer")
			who := f.up(t, launch.HostID, f.start(t, "helper", "@asks").Agent)
			var question string
			until(t, "the question", func() bool {
				a, err := readAgent(t.Context(), f.db, launch.HostID, who.Agent)
				if err != nil || len(a.Questions) == 0 {
					return false
				}
				question = a.Questions[0].ID
				return true
			})
			all, bad, err := Agents(t.Context(), f.db, launch.HostID, untold)
			check(t, errors.Join(bad, err))
			i := slices.IndexFunc(all, func(a hub.Agent) bool { return a.Term == who.Agent })
			if since := all[i].Questions[0].Since; since != 0 {
				t.Error("dated as it was found:", since)
			}
			var session string
			check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", who.Agent).Scan(&session))
			file := filepath.Join(f.s.Home, ".claude/projects/-tmp", session+".jsonl")
			check(t, os.MkdirAll(filepath.Dir(file), 0700))
			check(t, os.WriteFile(file, []byte(`{"type":"assistant","timestamp":"2026-12-20T10:00:00Z","message":{"role":"assistant",`+
				`"content":[{"type":"tool_use","id":"toolu_1","name":"`+tool+`","input":{}}]}}`+"\n"), 0600))
			var mu sync.Mutex
			var got map[string]int64
			f.m.recall(func(a AgentRun, _ adapter.Activity, _ int64, asked map[string]int64) {
				mu.Lock()
				defer mu.Unlock()
				if a.Agent == who.Agent {
					got = asked
				}
			})
			want := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC).UnixMilli()
			if len(got) != 1 || got[question] != want {
				t.Error(question, got)
			}
		})
	}
}
