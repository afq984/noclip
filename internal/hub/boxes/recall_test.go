package boxes

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// A new hub reads what each agent did last from the end of its session's file:
// the host's on this computer, a box's through the box.
func TestRecall(t *testing.T) {
	f := newTalkers(t)
	box := f.made
	want := map[string]claude.Activity{}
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
		want[a.Agent] = claude.Activity{Reply: said}
		if i == 1 {
			want[a.Agent] = claude.Activity{Reply: said, Step: "Edit docs/a.md"}
		}
	}
	got := map[string]claude.Activity{}
	var mu sync.Mutex
	f.m.recall(func(a AgentRun, what claude.Activity, at int64) {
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

// Anything in a box can stop the helper that reads there. That holds up no open
// conversation, and the agent is read again.
func TestRecallHungBox(t *testing.T) {
	f := newTalkers(t)
	boxed := f.owner(t, f.made, "boxed")
	host := f.owner(t, launch.HostID, "host")
	for _, a := range []StartedAgent{boxed, host} {
		var session string
		check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", a.Agent).Scan(&session))
		file := filepath.Join(f.s.Home, ".claude/projects/-tmp", session+".jsonl")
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
				if bytes.HasPrefix(b, []byte("/bin/bash\x00-c")) && bytes.Contains(b, []byte("noclip-range\x00")) {
					pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(p)))
					if syscall.Kill(pid, syscall.SIGSTOP) == nil {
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
		f.m.recall(func(a AgentRun, _ claude.Activity, _ int64) { told.Store(a.Box, true) })
		close(ended)
	}()
	var pid int
	select {
	case pid = <-stopped:
	case <-ended:
		t.Skip("the helper ended before it could be stopped")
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
