package input

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/transcript/conv"
)

func TestTextRedraw(t *testing.T) {
	for _, tc := range []struct{ change, outcome, reason string }{
		{"clears", "delivered", ""},
		{"draft", "refused", "input_busy"},
		{"working", "busy", ""},
		{"unknown", "refused", "status_unknown"},
		{"dialog", "refused", "dialog_open"},
		{"no input", "refused", "screen_changed"},
		{"session", "refused", "session_changed"},
		{"agent", "refused", "session_changed"},
		{"gone", "refused", "agent_gone"},
		{"prompt", "refused", "conversation_moved"},
	} {
		t.Run(tc.change, func(t *testing.T) {
			s, b, path := setup(t)
			b.ansi = box("/compact")
			if tc.change == "draft" {
				b.ansi = box("my unfinished draft")
			}
			synctest.Test(t, func(t *testing.T) {
				// Keep the old frame through one more poll.
				b.onResolve = func() {
					if b.reads != 2 || tc.change == "draft" {
						return
					}
					b.ansi = box("")
					switch tc.change {
					case "working":
						b.agent.Status, b.agent.CompletionSeq = "working", 23
						b.ansi = box("/compact")
					case "unknown":
						b.agent.Status = "unknown"
					case "dialog":
						b.ansi = fixture(t, "permission-bash")
					case "no input":
						b.ansi = "no composer"
					case "session":
						file := filepath.Join(s.Resolver.Home, ".claude/sessions/42.json")
						if err := os.WriteFile(file, []byte(`{"pid":42,"sessionId":"22222222-2222-2222-2222-222222222222","procStart":100}`), 0600); err != nil {
							t.Fatal(err)
						}
					case "agent":
						b.agent.Agent = "codex"
					case "gone":
						b.resolveError = &proto.Error{Code: "terminal_not_found"}
					case "prompt":
						if err := os.WriteFile(path, []byte(`{"type":"user","message":{"content":"from the terminal"}}`+"\n"), 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
				p := params("text")
				if tc.change == "clears" {
					assertTextDelivered(t, s, b, path, p, "")
					return
				}
				start := time.Now()
				got, err := s.Send(t.Context(), p)
				if err != nil || got.Outcome != tc.outcome || got.Reason != tc.reason || len(b.calls) != 0 {
					t.Fatalf("after %d reads: %+v, %v, typed %v", b.reads, got, err, b.calls)
				}
				if tc.change == "working" && got.CompletionSeq != 23 {
					t.Fatalf("busy reported stale completion sequence %d", got.CompletionSeq)
				}
				if tc.change == "draft" && (b.ansi != box("my unfinished draft") || b.reads < 2 || time.Since(start) > time.Second) {
					t.Fatal(b.ansi, b.reads, time.Since(start))
				}
			})
		})
	}
}

func TestTextRedrawBlankFrame(t *testing.T) {
	for _, tc := range []struct {
		name       string
		blankReads []int
	}{
		{"single", []int{2}},
		{"separated", []int{2, 4}},
		{"last poll", []int{6}}, // 250 ms after the initial read
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, b, _ := setup(t)
			synctest.Test(t, func(t *testing.T) {
				const original = "my unfinished draft"
				draft := original
				b.onRead = func() {
					b.ansi = box(draft)
					if slices.Contains(tc.blankReads, b.reads) {
						b.ansi = box("")
					}
				}
				b.onText = func(_ context.Context, text string) error {
					draft += text
					return nil
				}
				got, err := s.Send(t.Context(), params("text"))
				if err != nil || got.Outcome != "refused" || got.Reason != "input_busy" ||
					b.reads <= slices.Max(tc.blankReads) || draft != original || len(b.calls) != 0 {
					t.Fatal(got, err, b.reads, draft, b.calls)
				}
			})
		})
	}
}

func TestTextRedrawUserSubmit(t *testing.T) {
	s, b, _ := setup(t)
	synctest.Test(t, func(t *testing.T) {
		b.ansi = box("from the terminal")
		var submitted time.Time
		b.onRead = func() {
			if b.reads == 2 {
				// Enter cleared the input after Resolve sampled idle.
				submitted = time.Now()
				b.ansi = box("")
			}
		}
		b.onResolve = func() {
			if !submitted.IsZero() && time.Since(submitted) >= 50*time.Millisecond {
				b.agent.Status, b.agent.CompletionSeq = "working", 24
			}
		}
		b.onText = func(_ context.Context, text string) error { b.ansi = box(text); return nil }
		b.onKeys = func(context.Context, []string) error {
			b.ansi, b.agent.Status = box(""), "working"
			return nil
		}
		got, err := s.Send(t.Context(), params("text"))
		if err != nil || got.Outcome != "busy" || got.CompletionSeq != 24 || len(b.calls) != 0 {
			t.Fatal(got, err, b.calls)
		}
	})
}

func TestTextRedrawDeadline(t *testing.T) {
	t.Run("confirm empty", func(t *testing.T) {
		s, b, _ := setup(t)
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
			defer cancel()
			b.ansi = box("previous submission")
			b.onRead = func() {
				if b.reads == 2 {
					b.ansi = box("")
				}
			}
			got, err := s.Send(ctx, params("text"))
			if err != nil || got.Reason != "timeout_before_typing" || b.reads != 2 || len(b.calls) != 0 {
				t.Fatal(got, err, b.reads, b.calls)
			}
		})
	})
	t.Run("during session lookup", func(t *testing.T) {
		s, b, _ := setup(t)
		synctest.Test(t, func(t *testing.T) {
			b.ansi = box("last submission")
			resolve := s.Resolver.ProcessInfo
			s.Resolver.ProcessInfo = func(ctx context.Context, pane string) ([]conv.Process, error) {
				if b.reads == 1 {
					return resolve(ctx, pane)
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			start := time.Now()
			got, err := s.Send(t.Context(), params("text"))
			if err != nil || got.Reason != "timeout_before_typing" || len(b.calls) != 0 || time.Since(start) != 5*time.Second {
				t.Fatal(got, err, b.calls, time.Since(start))
			}
		})
	})
	for _, budget := range []time.Duration{5 * time.Second, 100 * time.Millisecond} {
		t.Run(budget.String(), func(t *testing.T) {
			s, b, _ := setup(t)
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				if budget < 5*time.Second {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, budget)
					defer cancel()
				}
				b.ansi = box("last submission")
				b.onRead = func() {
					if b.reads == 1 {
						time.Sleep(budget - time.Millisecond)
					} else {
						b.ansi = box("")
					}
				}
				start := time.Now()
				got, err := s.Send(ctx, params("text"))
				if err != nil || got.Outcome != "failed" || got.Reason != "timeout_before_typing" ||
					len(b.calls) != 0 || b.reads != 1 || time.Since(start) != budget {
					t.Fatal(got, err, b.calls, b.reads, time.Since(start))
				}
			})
		})
	}
}

func TestTextRedrawLock(t *testing.T) {
	s, b, _ := setup(t)
	synctest.Test(t, func(t *testing.T) {
		first, second := params("text"), params("text")
		second.SendID, second.Text = "s2", "second"
		b.ansi = box("previous submission")
		b.onRead = func() {
			if b.reads == 2 {
				b.ansi = box("")
			}
		}
		b.onText = func(_ context.Context, text string) error { b.ansi = box(text); return nil }
		b.onKeys = func(context.Context, []string) error {
			b.ansi, b.agent.Status = box(""), "working"
			return nil
		}
		done := make(chan coordapi.SendResult, 1)
		go func() {
			r, err := s.Send(t.Context(), first)
			if err != nil {
				t.Error(err)
			}
			done <- r
		}()
		synctest.Wait() // first sender is waiting for the redraw
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		other, err := s.Send(ctx, second)
		if err != nil || other.Reason != "lock_timeout" {
			t.Error(other, err)
		}
		if got := <-done; got.Outcome != "delivered" {
			t.Error(got)
		}
		other, err = s.Send(t.Context(), second)
		if err != nil || other.Outcome != "busy" || !slices.Equal(b.texts, []string{first.Text}) ||
			len(b.keyCalls) != 1 || !slices.Equal(b.keyCalls[0], []string{"Enter"}) {
			t.Fatal(other, err, b.texts, b.keyCalls)
		}
	})
}
