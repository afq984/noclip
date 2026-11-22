package input

import (
	"context"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func answerScreen(text string, pointer int, wizard bool) string {
	header := "☐ Color"
	if wizard {
		header = "←  ☒ Fruit  ☐ Drink  ✔ Submit  →"
	}
	value := text
	if value == "" {
		value = "Type something."
	}
	rows := []string{"────────────────────────────────────────────────────────────", header, "Which color?", "", "  1. Red", "  2. Blue", "  3. " + value, "────────────────────────────────────────────────────────────", "  4. Chat about this", "", "Enter to select · ↑/↓ to navigate · Esc to cancel"}
	optionRow := map[int]int{1: 4, 2: 5, 3: 6, 4: 8}
	if row, ok := optionRow[pointer]; ok {
		rows[row] = strings.Replace(rows[row], "  ", "❯ ", 1)
	}
	if pointer == 3 {
		rows[len(rows)-1] += " · ctrl+g to edit in nano"
	}
	return strings.Join(rows, "\n")
}

func TestAnswerCaptures(t *testing.T) {
	paths, _ := filepath.Glob("../../testdata/collie/claude/answer/*.txt")
	if len(paths) < 8 {
		t.Fatal("missing measured captures")
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			b, e := os.ReadFile(path)
			if e != nil {
				t.Fatal(e)
			}
			a := profile.For("claude").Analyze(screen.Parse(string(b)))
			// Review is a separate submit dialog, without an answer field.
			if strings.Contains(path, "review") {
				return
			}
			if a.AnswerField == nil {
				t.Fatalf("field missing: %+v", a.Dialog)
			}
			if (strings.Contains(path, "focused") || strings.Contains(path, "cleared")) != a.AnswerField.Focused {
				t.Fatal(a.AnswerField)
			}
			if strings.Contains(path, "empty") || strings.Contains(path, "cleared") {
				if a.AnswerField.Text != "" {
					t.Fatal(a.AnswerField)
				}
			} else if a.AnswerField.Text == "" || strings.Contains(a.AnswerField.Text, "Type something") {
				t.Fatal(a.AnswerField)
			}
		})
	}
}

func TestAnswerRecipe(t *testing.T) {
	for _, wizard := range []bool{false, true} {
		for _, initial := range []string{"", "old desk answer"} {
			t.Run(fmt.Sprint(wizard, initial), func(t *testing.T) {
				s, b, _ := setup(t)
				b.agent.Status = "blocked"
				text, pointer := initial, 1
				b.ansi = answerScreen(text, pointer, wizard)
				b.onKeys = func(_ context.Context, ks []string) error {
					switch ks[0] {
					case "3":
						if text != "" {
							t.Fatal("filled field digit would submit")
						}
						pointer = 3
					case "Down":
						pointer++
					case "Up":
						pointer--
					case "ctrl+u":
						text = ""
					case "Enter":
						if text != "Teal" || pointer != 3 {
							t.Fatal("unverified Enter")
						}
						b.ansi = box("")
						return nil
					}
					b.ansi = answerScreen(text, pointer, wizard)
					return nil
				}
				b.onText = func(_ context.Context, v string) error {
					if pointer != 3 || text != "" {
						t.Fatal("not empty/focused")
					}
					text = v
					b.ansi = answerScreen(text, pointer, wizard)
					return nil
				}
				p := params("ask")
				p.Option = "3"
				p.Text = "Teal"
				p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(b.ansi)}
				r, e := s.Send(context.Background(), p)
				if e != nil || r.Outcome != "delivered" {
					t.Fatal(r, e, b.calls, b.keyCalls)
				}
			})
		}
	}
}

func TestAnswerStopsAtEachDifference(t *testing.T) {
	for _, mode := range []string{"desk", "focus", "clear", "echo", "session", "sequence", "dialog", "pointer", "oversize", "unsupported", "commit"} {
		t.Run(mode, func(t *testing.T) {
			s, b, _ := setup(t)
			b.agent.Status = "blocked"
			text, pointer := "", 1
			if mode == "clear" || mode == "pointer" {
				text = "old"
			}
			if mode == "pointer" {
				pointer = 0
			}
			b.ansi = answerScreen(text, pointer, false)
			p := params("ask")
			p.Option = "3"
			p.Text = "Teal"
			p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(b.ansi)}
			if mode == "oversize" {
				p.Text = strings.Repeat("x", 2000)
			}
			if mode == "unsupported" {
				p.Option = "1"
			}
			b.onKeys = func(_ context.Context, ks []string) error {
				if ks[0] == "Enter" {
					t.Fatal("committing Enter after mismatch")
				}
				switch mode {
				case "desk":
					text = "someone else"
				case "focus":
					return nil
				case "sequence":
					b.agent.StateSeq++
				case "session":
					b.agent.Pane = "new"
				case "dialog":
					b.ansi = strings.Replace(b.ansi, "Which color?", "Which fruit?", 1)
					return nil
				default:
					if ks[0] == "3" {
						pointer = 3
					}
					if ks[0] == "Down" {
						pointer++
					}
					if ks[0] == "ctrl+u" && mode != "clear" {
						text = ""
					}
				}
				b.ansi = answerScreen(text, pointer, false)
				return nil
			}
			b.onText = func(_ context.Context, v string) error {
				text = "wrong"
				if mode == "commit" {
					text = v
				}
				b.ansi = answerScreen(text, pointer, false)
				return nil
			}
			if mode == "commit" {
				b.onRead = func() {
					if len(b.texts) > 0 && b.reads > 4 {
						b.ansi = answerScreen("desk raced", 3, false)
					}
				}
			}
			r, e := s.Send(context.Background(), p)
			want := map[string]string{"desk": "answer_field_busy", "focus": "answer_not_focused", "clear": "answer_not_cleared", "echo": "answer_not_echoed", "session": "session_changed", "sequence": "dialog_changed", "dialog": "dialog_changed", "pointer": "answer_not_focused", "oversize": "answer_not_visible", "unsupported": "not_supported", "commit": "answer_not_echoed"}[mode]
			if e != nil || r.Reason != want || r.Outcome == "delivered" {
				t.Fatal(r, e, b.calls)
			}
		})
	}
}

func TestAnswerWrappedClearAndExactCommit(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	text := "old words\n     middle line\n     final words"
	pointer := 1
	b.ansi = answerScreen(text, pointer, false)
	rounds := 0
	b.onKeys = func(_ context.Context, ks []string) error {
		switch ks[0] {
		case "3":
			t.Fatal("filled digit sent")
		case "Down":
			pointer++
		case "ctrl+u":
			rounds++
			parts := strings.Split(text, "\n")
			text = strings.Join(parts[1:], "\n")
		case "Enter":
			if rounds != 3 || text != "Teal" {
				t.Fatal(rounds, text)
			}
			b.ansi = box("")
			return nil
		}
		b.ansi = answerScreen(text, pointer, false)
		return nil
	}
	b.onText = func(_ context.Context, v string) error {
		text = v
		b.ansi = answerScreen(text, pointer, false)
		return nil
	}
	p := params("ask")
	p.Option = "3"
	p.Text = "Teal"
	p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(b.ansi)}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Outcome != "delivered" || rounds != 3 {
		t.Fatal(r, e, rounds)
	}
}

func TestAnswerDeskDriftBeforeFirstByte(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	b.ansi = answerScreen("seen", 1, false)
	p := params("ask")
	p.Option = "3"
	p.Text = "Teal"
	p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(b.ansi)}
	b.onRead = func() {
		if b.reads == 2 {
			b.ansi = answerScreen("someone else", 1, false)
		}
	}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Outcome != "refused" || r.Reason != "answer_field_busy" || len(b.calls) != 0 {
		t.Fatal(r, e, b.calls)
	}
}

func TestAnswerPlaceholderPrefixIsFilled(t *testing.T) {
	a := profile.For("claude").Analyze(screen.Parse(answerScreen("Type something different", 1, false)))
	if a.AnswerField == nil || a.AnswerField.Text != "Type something different" {
		t.Fatal(a.AnswerField)
	}
}

func TestAnswerPointerAndMarkerDriftStop(t *testing.T) {
	for _, mode := range []string{"unexpected_pointer", "new_marker"} {
		t.Run(mode, func(t *testing.T) {
			s, b, _ := setup(t)
			b.agent.Status = "blocked"
			b.ansi = answerScreen("seen", 1, false)
			p := params("ask")
			p.Option = "3"
			p.Text = "Teal"
			p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(b.ansi)}
			b.onKeys = func(_ context.Context, ks []string) error {
				if ks[0] != "Down" {
					t.Fatal("continued after drift", ks)
				}
				if mode == "unexpected_pointer" {
					b.ansi = answerScreen("seen", 4, false)
				} else {
					b.ansi = answerScreen("seen ✔", 2, false)
				}
				return nil
			}
			r, e := s.Send(context.Background(), p)
			want := "answer_not_focused"
			if mode == "new_marker" {
				want = "answer_field_busy"
			}
			if e != nil || r.Reason != want || len(b.keyCalls) != 1 || len(b.texts) != 0 {
				t.Fatal(r, e, b.keyCalls)
			}
		})
	}
}

func TestAnswerSessionChangedDuringRead(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	b.ansi = answerScreen("seen", 1, false)
	p := params("ask")
	p.Option = "3"
	p.Text = "Teal"
	p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(b.ansi)}
	b.onRead = func() {
		if b.reads == 2 {
			b.agent.StateSeq++
		}
	}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Outcome != "refused" || r.Reason != "dialog_changed" || len(b.calls) != 0 {
		t.Fatal(r, e, b.calls)
	}
}
