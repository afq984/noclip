package input

import (
	"context"
	"errors"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"strings"
	"testing"
)

func TestModeFooterChangesStableAim(t *testing.T) {
	s, b, _ := setup(t)
	seen := box("") + "\n⏵⏵ accept edits on (shift+tab to cycle)"
	b.ansi = box("") + "\n⏸ plan mode on (shift+tab to cycle)"
	p := params("keys")
	p.Stable = profile.For("claude").Analyze(screen.Parse(seen)).Stable
	p.Keys = []string{"shift+tab"}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Outcome != "refused" || len(b.calls) != 0 {
		t.Fatal(r, e, b.calls)
	}
}
func TestDraftBlocksRawAndKeys(t *testing.T) {
	for _, op := range []string{"raw", "keys"} {
		t.Run(op, func(t *testing.T) {
			s, b, _ := setup(t)
			p := params(op)
			p.Stable = profile.For("claude").Analyze(screen.Parse(box(""))).Stable
			p.Keys = []string{"Backspace"}
			b.ansi = box("desk draft")
			r, e := s.Send(context.Background(), p)
			if e != nil || r.Reason != "input_busy" || len(b.calls) != 0 {
				t.Fatal(r, e, b.calls)
			}
		})
	}
}
func TestIdleDraftBlocksInterrupt(t *testing.T) {
	for _, status := range []string{"idle", "done", "blocked", "unknown"} {
		t.Run(status, func(t *testing.T) {
			s, b, _ := setup(t)
			b.agent.Status = status
			b.ansi = box("desk draft")
			p := params("interrupt")
			p.Key = "ctrl+c"
			r, e := s.Send(context.Background(), p)
			if e != nil || r.Outcome != "refused" || r.Reason != "input_busy" || len(b.calls) != 0 {
				t.Fatal(r, e, b.calls)
			}
		})
	}
}
func TestEnterRechecksStatusAndScreen(t *testing.T) {
	for _, mode := range []string{"status", "dialog", "draft", "status_after_read"} {
		t.Run(mode, func(t *testing.T) {
			s, b, _ := setup(t)
			p := params("text")
			b.onText = func(context.Context, string) error { b.ansi = box(p.Text); return nil }
			b.onKeys = func(context.Context, []string) error { return errors.New("Enter must not be called") }
			if mode == "status" {
				b.onResolve = func() {
					if len(b.texts) > 0 {
						b.agent.Status = "blocked"
					}
				}
			} else {
				b.onRead = func() {
					if b.reads >= 3 {
						if mode == "status_after_read" {
							b.agent.Status = "blocked"
						} else if mode == "dialog" {
							b.ansi = fixture(t, "permission-bash")
						} else {
							b.ansi = box("desk replaced the echoed draft")
						}
					}
				}
			}
			r, e := s.Send(context.Background(), p)
			if e != nil || len(b.keyCalls) != 0 || r.Outcome != "unconfirmed" {
				t.Fatal(r, e, b.keyCalls)
			}
		})
	}
}
func TestRawTabBracketed(t *testing.T) {
	s, b, _ := setup(t)
	p := params("raw")
	p.Text = "fix\tthis"
	p.Stable = profile.For("claude").Analyze(screen.Parse(b.ansi)).Stable
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Outcome != "delivered" || len(b.texts) != 1 || !strings.HasPrefix(b.texts[0], "\x1b[200~") {
		t.Fatal(r, e, b.texts)
	}
}

func TestRawAndKeysRefuseDraftWithStaleStable(t *testing.T) {
	s, b, _ := setup(t)
	seen := "answer\n──────────\n❯ \n──────────\n⏵⏵ accept edits on (shift+tab to cycle)"
	stable := profile.For("claude").Analyze(screen.Parse(seen)).Stable
	b.ansi = "answer\n──────────\n❯ drop the prod table? no wait\n──────────\n⏸ plan mode on (shift+tab to cycle)"
	p := params("raw")
	p.Stable, p.Text, p.Submit = stable, "yes", true
	r, _ := s.Send(context.Background(), p)
	t.Logf("raw outcome=%+v texts=%q keys=%v", r, b.texts, b.keyCalls)
	if r.Outcome != "refused" || len(b.calls) != 0 {
		t.Fatal("raw must refuse a draft", r)
	}
	k := params("keys")
	k.Stable, k.Keys, k.Text = stable, []string{"shift+tab"}, ""
	r, _ = s.Send(context.Background(), k)
	t.Logf("keys outcome=%s keys=%v", r.Outcome, b.keyCalls)
	if r.Outcome != "refused" || len(b.calls) != 0 {
		t.Fatal("keys must refuse a draft", r)
	}
}

// Composer tabs are sent inside bracketed paste.

func TestComposerTabBracketed(t *testing.T) {
	s, b, _ := setup(t)
	b.onText = func(context.Context, string) error { b.ansi = box("fix\tthis"); return nil }
	p := params("text")
	p.Text = "fix\tthis"
	s.Send(context.Background(), p)
	t.Logf("texts=%q", b.texts)
	if len(b.texts) != 1 || !strings.HasPrefix(b.texts[0], "\x1b[200~") || !strings.HasSuffix(b.texts[0], "\x1b[201~") {
		t.Fatal("tab must be bracketed")
	}
}
