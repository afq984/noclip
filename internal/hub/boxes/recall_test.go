package boxes

import (
	"bytes"
	"errors"
	"fmt"
	"os"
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

// Anything in a box can stop the program that reads there. That holds up no open
// conversation, and the agent is read again.
func TestRecallHungBox(t *testing.T) {
	f := newTalkers(t)
	f.owner(t, f.made, "boxed")
	host := f.owner(t, launch.HostID, "host")
	sessions, err := f.db.DB.Query("SELECT session FROM box_drivers")
	check(t, err)
	defer sessions.Close()
	for sessions.Next() {
		var session string
		check(t, sessions.Scan(&session))
		file := filepath.Join(f.s.Home, ".claude/projects/-tmp", session+".jsonl")
		check(t, os.MkdirAll(filepath.Dir(file), 0700))
		check(t, os.WriteFile(file, []byte(`{"type":"user","timestamp":"2026-12-20T09:00:00Z","message":{"role":"user","content":"go"},"promptSource":"typed"}`+"\n"), 0600))
	}
	check(t, sessions.Err())
	// The first one in the box is stopped.
	said := filepath.Join(t.TempDir(), "pid")
	script := filepath.Join(t.TempDir(), "ops")
	check(t, os.WriteFile(script, fmt.Appendf(nil, "#!/bin/sh\nif ! [ -e %[1]s ]; then echo $$ >%[1]s.new; /bin/mv %[1]s.new %[1]s; kill -STOP $$; fi\nexec %[2]s\n",
		said, opsProgram), 0700))
	opsAre(t, script)
	var told sync.Map
	ended := make(chan struct{})
	go func() {
		f.m.recall(func(a AgentRun, _ adapter.Activity, _ int64, _ map[string]int64) { told.Store(a.Box, true) })
		close(ended)
	}()
	var pid int
	until(t, "the program to stop", func() bool {
		b, err := os.ReadFile(said)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(b)))
		check(t, err)
		stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		return bytes.Contains(stat, []byte(") T "))
	})
	r, err := f.m.Converse(launch.HostID, host.Agent)
	check(t, err)
	defer r.Close()
	begun := time.Now()
	until(t, "the conversation", func() bool { return len(r.Next().Entries) > 0 })
	if took := time.Since(begun); took > slowRead+10*time.Second {
		t.Error("held up for ", took)
	}
	if _, ok := told.Load(f.made); ok {
		t.Error("the box's agent was read by a stopped program")
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH { // the hub may have given it up
		t.Error(err)
	}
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
