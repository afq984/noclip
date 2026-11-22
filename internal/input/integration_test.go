package input

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript/conv"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIsolatedHerdrAskAndKeys(t *testing.T) {
	m := testherdr.New(t)
	t.Setenv("XDG_RUNTIME_DIR", m.Home+"/runtime_dir")
	b, e := os.ReadFile("../../testdata/collie/codex/exec-two.txt")
	if e != nil {
		t.Fatal(e)
	}
	m.Replay(t, string(b))
	m.Report(t, "codex", "blocked")
	a, e := m.Client.Resolve(context.Background(), m.Terminal)
	if e != nil {
		t.Fatal(e)
	}
	var v screen.Snapshot
	testherdr.Wait(t, func() bool {
		v, e = screen.Read(context.Background(), m.Client, a, profile.For("codex"))
		return e == nil && v.Analysis.Dialog != nil && v.Analysis.Dialog.Parsed
	})
	t.Logf("captured screen rows=%d styles=%d", len(v.Frame.Lines), len(v.Frame.Styles))
	if len(v.Frame.Styles) < 2 {
		t.Fatal("SGR lost")
	}
	s := Service{Backend: m.Client, Socket: m.Client.Socket}
	p := coordapi.SendParams{Terminal: m.Terminal, Agent: "codex", SendID: "s1", Op: "ask", Dialog: &coordapi.DialogAim{BlockSeq: a.StateSeq, Hash: "stale"}, Option: "1"}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Outcome != "refused" || r.Reason != "dialog_changed" {
		t.Fatal(r, e)
	}
	data, _ := os.ReadFile(m.Input)
	if len(data) != 0 {
		t.Fatal("stale aim typed", data)
	}
	p.Dialog.Hash = v.Analysis.Dialog.Hash
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			b, _ := os.ReadFile(m.Input)
			if len(b) > 0 {
				f, e := os.OpenFile(m.TTY, os.O_WRONLY, 0)
				if e == nil {
					f.WriteString("\x1b[2J\x1b[Hdone\r\n")
					f.Close()
					m.Client.Call(context.Background(), "pane.report_agent", map[string]any{"pane_id": m.Pane, "source": "input-test", "agent": "codex", "state": "idle", "seq": 2})
				}
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	r, e = s.Send(context.Background(), p)
	<-done
	if e != nil || r.Outcome != "delivered" {
		t.Fatal(r, e)
	}
	data, _ = os.ReadFile(m.Input)
	if string(data) != "y" {
		t.Fatalf("printed key wanted y, got %q", data)
	}
	// Every documented public key name must be accepted by pinned herdr 0.9.5.
	for key := range keys {
		if e = m.Client.SendKeys(context.Background(), m.Pane, []string{key}); e != nil {
			t.Errorf("key %s: %v", key, e)
		}
	}
	// Scrolled reads still end at the live screen and request only viewport_rows.
	for i := 0; i < 100; i++ {
		f, e := os.OpenFile(m.TTY, os.O_WRONLY, 0)
		if e != nil {
			t.Fatal(e)
		}
		f.WriteString("scrollback\r\n")
		f.Close()
	}
	m.Paint(t, "\x1b[31mlive bottom\x1b[0m\r\n")
	testherdr.Wait(t, func() bool {
		raw, e := m.Client.PaneRead(context.Background(), m.Pane, "visible", 0)
		return e == nil && strings.Contains(raw, "live bottom")
	})
	m.Call(t, "pane.scroll", map[string]any{"pane_id": m.Pane, "offset_from_bottom": 5}, nil)
	v, e = screen.Read(context.Background(), m.Client, a, profile.For("generic"))
	if e != nil || !v.Frame.Scrolled || !strings.Contains(strings.Join(v.Text, "\n"), "live bottom") {
		t.Fatal("scrolled live read", v.Frame.Scrolled, v.Text, e)
	}
}
func TestMachineLock(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	ctx := context.Background()
	unlock, e := lock(ctx, "socket", "t")
	if e != nil {
		t.Fatal(e)
	}
	entered := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		u, e := lock(ctx, "socket", "t")
		if e == nil {
			close(entered)
			u()
		}
	}()
	select {
	case <-entered:
		t.Fatal("lock interleaved")
	case <-time.After(100 * time.Millisecond):
	}
	// Another terminal does not share the lock.
	other, e := lock(ctx, "socket", "other")
	if e != nil {
		t.Fatal(e)
	}
	other()
	unlock()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("lock not released")
	}
	wg.Wait()
}

func TestIsolatedHerdrTextLatency(t *testing.T) {
	m := testherdr.New(t)
	t.Setenv("XDG_RUNTIME_DIR", m.Home+"/runtime_dir")
	m.Replay(t, box("")+"\r\n")
	m.Report(t, "claude", "idle")
	ps, e := m.Client.ProcessInfo(context.Background(), m.Pane)
	if e != nil || len(ps) == 0 {
		t.Fatal(ps, e)
	}
	pid := ps[0].PID
	stat, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if e != nil {
		t.Fatal(e)
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	start := fields[19]
	dir := filepath.Join(m.Home, ".claude/sessions")
	os.MkdirAll(dir, 0700)
	if e = os.WriteFile(filepath.Join(dir, fmt.Sprint(pid)+".json"), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":%s}`, pid, sessionID, start)), 0600); e != nil {
		t.Fatal(e)
	}
	transcriptPath := filepath.Join(m.Home, ".claude/projects/p", sessionID+".jsonl")
	os.MkdirAll(filepath.Dir(transcriptPath), 0700)
	os.WriteFile(transcriptPath, []byte("{}\n"), 0600)
	resolver := conv.Resolver{Home: m.Home, ProcessInfo: func(ctx context.Context, pane string) ([]conv.Process, error) {
		ps, e := m.Client.ProcessInfo(ctx, pane)
		out := make([]conv.Process, len(ps))
		for i, p := range ps {
			out[i] = conv.Process{PID: p.PID, Name: p.Name}
		}
		return out, e
	}}
	var samples []time.Duration
	s := Service{Backend: m.Client, Socket: m.Client.Socket, Resolver: resolver, Typed: func(d time.Duration) { samples = append(samples, d) }}
	inputOffset := 0
	for i := 0; i < 12; i++ {
		if i > 0 {
			m.Report(t, "claude", "idle")
		}
		text := fmt.Sprintf("probe %d", i)
		p := params("text")
		p.Terminal = m.Terminal
		p.SendID = fmt.Sprint("s", i)
		p.Text = text
		prompts, e := resolver.Service(resolver.ByKey(p.Conv.Key)).PromptShas(context.Background(), nil)
		if e != nil {
			t.Fatal(e)
		}
		if len(prompts) > 0 {
			after := prompts[len(prompts)-1].ID
			p.Conv.After = &after
		}
		base := inputOffset
		child, stop := context.WithTimeout(context.Background(), 5*time.Second)
		done := make(chan error, 1)
		go func() {
			defer close(done)
			echoed := false
			for {
				select {
				case <-child.Done():
					done <- child.Err()
					return
				default:
				}
				b, e := os.ReadFile(m.Input)
				if e != nil {
					done <- e
					return
				}
				if len(b) >= base+len(text) && !echoed {
					f, e := os.OpenFile(m.TTY, os.O_WRONLY, 0)
					if e != nil {
						done <- e
						return
					}
					_, e = f.WriteString("\x1b[2J\x1b[H" + strings.ReplaceAll(box(text), "\n", "\r\n"))
					f.Close()
					if e != nil {
						done <- e
						return
					}
					echoed = true
				}
				if len(b) > base+len(text) {
					row, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": text}})
					f, e := os.OpenFile(transcriptPath, os.O_APPEND|os.O_WRONLY, 0600)
					if e != nil {
						done <- e
						return
					}
					_, e = f.Write(append(row, '\n'))
					f.Close()
					if e != nil {
						done <- e
						return
					}
					tty, e := os.OpenFile(m.TTY, os.O_WRONLY, 0)
					if e != nil {
						done <- e
						return
					}
					_, e = tty.WriteString("\x1b[2J\x1b[H" + strings.ReplaceAll(box(""), "\n", "\r\n"))
					tty.Close()
					done <- e
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		out, e := s.Send(context.Background(), p)
		stop()
		workerErr := <-done
		if e != nil || workerErr != nil || out.Outcome != "delivered" || out.PromptID == "" {
			t.Fatal(out, e, workerErr)
		}
		b, _ := os.ReadFile(m.Input)
		inputOffset = len(b)
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	t.Logf("aim check → send_text ack (isolated real herdr), n=%d median=%s p95=%s", len(samples), samples[len(samples)/2], samples[(len(samples)*95+99)/100-1])
}
