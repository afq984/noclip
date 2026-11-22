package input

import (
	"context"
	"github.com/afq984/noclip/internal/coordapi"
	"strings"
	"testing"
)

func typedParams(b *backend) coordapi.SendParams {
	p := params("ask")
	p.Option = "3"
	p.Text = "Teal"
	p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(b.ansi)}
	return p
}

func TestAnswerRedactedDeskValueNeverCleared(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	b.ansi = answerScreen("ghp_"+strings.Repeat("a", 36), 1, false)
	r, e := s.Send(context.Background(), typedParams(b))
	if e != nil || r.Outcome != "refused" || r.Reason != "answer_field_busy" || len(b.calls) != 0 {
		t.Fatal(r, e, b.calls)
	}
}

func TestAnswerWalksFromBelowAndMarkedEmpty(t *testing.T) {
	for _, held := range []string{"old desk value", "✔"} {
		t.Run(held, func(t *testing.T) {
			s, b, _ := setup(t)
			b.agent.Status = "blocked"
			text, pointer := held, 4
			render := func() {
				value := text
				if held == "✔" {
					value = "Type something. ✔"
					if text != "✔" {
						value = text + " ✔"
					}
				}
				b.ansi = answerScreen(value, pointer, true)
			}
			render()
			p := typedParams(b)
			b.onKeys = func(_ context.Context, ks []string) error {
				switch ks[0] {
				case "Up":
					pointer = 3
				case "Down", "3":
					t.Fatal("walk from below required", ks)
				case "ctrl+u":
					text = ""
				case "Enter":
					if text != "Teal" || pointer != 3 {
						t.Fatal(text, pointer)
					}
					b.ansi = box("")
					return nil
				}
				render()
				return nil
			}
			b.onText = func(_ context.Context, v string) error { text = v; render(); return nil }
			r, e := s.Send(context.Background(), p)
			if e != nil || r.Outcome != "delivered" || b.keyCalls[0][0] != "Up" {
				t.Fatal(r, e, b.keyCalls)
			}
		})
	}
}

func TestAnswerFinalReadAfterSettledPaste(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	text, pointer := "", 1
	pastedAt := -1
	render := func() { b.ansi = answerScreen(text, pointer, false) }
	render()
	p := typedParams(b)
	b.onKeys = func(_ context.Context, ks []string) error {
		if ks[0] == "Enter" {
			t.Fatal("committed after desk race")
		}
		pointer = 3
		render()
		return nil
	}
	b.onText = func(_ context.Context, v string) error { text = v; pastedAt = b.reads; render(); return nil }
	b.onRead = func() {
		if pastedAt >= 0 && b.reads == pastedAt+3 {
			text = "TealX"
			render()
		}
	}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Reason != "answer_not_echoed" || len(b.keyCalls) != 1 {
		t.Fatal(r, e, b.keyCalls)
	}
}

func TestAnswerEachClearRoundRechecksDeskText(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	text, pointer := "first rest", 3
	clearedAt := -1
	clears := 0
	render := func() { b.ansi = answerScreen(text, pointer, false) }
	render()
	p := typedParams(b)
	b.onKeys = func(_ context.Context, ks []string) error {
		if ks[0] != "ctrl+u" {
			t.Fatal("unexpected key", ks)
		}
		clears++
		if clears > 1 {
			t.Fatal("erased raced desk text")
		}
		text = "rest"
		clearedAt = b.reads
		render()
		return nil
	}
	b.onRead = func() {
		if clearedAt >= 0 && b.reads == clearedAt+3 {
			text = "someone else"
			render()
		}
	}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Reason != "answer_field_busy" || clears != 1 || len(b.texts) != 0 {
		t.Fatal(r, e, b.calls)
	}
}

func TestAnswerClearAllowsDeletionOnly(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	b.ansi = answerScreen("old desk text", 3, false)
	p := typedParams(b)
	clears := 0
	b.onKeys = func(_ context.Context, ks []string) error {
		clears++
		if clears > 1 || ks[0] != "ctrl+u" {
			t.Fatal("continued after non-deletion", ks)
		}
		b.ansi = answerScreen("new desk text", 3, false)
		return nil
	}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Reason != "answer_field_busy" || clears != 1 || len(b.texts) != 0 {
		t.Fatal(r, e, b.calls)
	}
}

func TestAnswerTwoFramePasteSettlesBeforeJudging(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	text, pointer := "", 1
	pastedAt := -1
	render := func() { b.ansi = answerScreen(text, pointer, false) }
	render()
	p := typedParams(b)
	b.onKeys = func(_ context.Context, ks []string) error {
		if ks[0] == "Enter" {
			if text != "Teal" {
				t.Fatal("partial commit")
			}
			b.ansi = box("")
			return nil
		}
		pointer = 3
		render()
		return nil
	}
	b.onText = func(_ context.Context, v string) error { text = v[:2]; pastedAt = b.reads; render(); return nil }
	b.onRead = func() {
		if pastedAt >= 0 && b.reads == pastedAt+4 {
			text = "Teal"
			render()
		}
	}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Outcome != "delivered" {
		t.Fatal(r, e, b.calls)
	}
}

func TestAnswerStableWrongPasteStopsBeforeFinalRead(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	text, pointer := "", 1
	pastedAt := -1
	render := func() { b.ansi = answerScreen(text, pointer, false) }
	render()
	p := typedParams(b)
	b.onKeys = func(_ context.Context, ks []string) error {
		if ks[0] == "Enter" {
			t.Fatal("wrong settled paste was accepted")
		}
		pointer = 3
		render()
		return nil
	}
	b.onText = func(_ context.Context, v string) error { text = "wrong"; pastedAt = b.reads; render(); return nil }
	b.onRead = func() {
		if pastedAt >= 0 && b.reads == pastedAt+3 {
			text = "Teal"
			render()
		}
	}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Reason != "answer_not_echoed" {
		t.Fatal(r, e, b.calls)
	}
}

func TestAnswerInitialEditorFocusBlocksDigit(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	b.ansi = answerScreen("", 1, false) + " · ctrl+g to edit in nano"
	p := typedParams(b)
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Outcome != "refused" || r.Reason != "answer_not_focused" || len(b.calls) != 0 {
		t.Fatal(r, e, b.calls)
	}
}

func TestAnswerRejectsUnreadableTextBeforeAnyByte(t *testing.T) {
	for _, value := range []string{strings.Repeat("w", 51), strings.Repeat("界", 26), "[ ]", "[✔]", strings.Repeat("word ", 9) + "2. answer", strings.Repeat("word ", 9) + "Enter to select", strings.Repeat("word ", 9) + "esc to cancel"} {
		t.Run(value, func(t *testing.T) {
			s, b, _ := setup(t)
			b.agent.Status = "blocked"
			b.ansi = answerScreen("", 1, false)
			p := typedParams(b)
			p.Text = value
			r, e := s.Send(context.Background(), p)
			if e != nil || r.Outcome != "refused" || r.Reason != "answer_not_visible" || len(b.calls) != 0 {
				t.Fatal(r, e, b.calls)
			}
		})
	}
	for _, v := range []string{" Teal", "Teal ", "Teal\n", ""} {
		if answerVisible(v, 60) {
			t.Fatal("unreadable input allowed", v)
		}
	}
	if !answerVisible("A normal answer with spaces", 60) {
		t.Fatal("readable answer rejected")
	}
}

func TestAnswerWalkFreshReadChecksDeskText(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	text, pointer := "old desk text", 1
	walkedAt := -1
	walks := 0
	render := func() { b.ansi = answerScreen(text, pointer, false) }
	render()
	p := typedParams(b)
	b.onKeys = func(_ context.Context, ks []string) error {
		walks++
		if walks > 1 || ks[0] != "Down" {
			t.Fatal("continued walking after desk edit", ks)
		}
		pointer = 2
		walkedAt = b.reads
		render()
		return nil
	}
	b.onRead = func() {
		if walkedAt >= 0 && b.reads == walkedAt+3 {
			text = "someone else"
			render()
		}
	}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Reason != "answer_field_busy" || walks != 1 {
		t.Fatal(r, e, b.calls)
	}
}

func TestAnswerUnsettledPasteNeverCommits(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	b.ansi = answerScreen("", 1, false)
	p := typedParams(b)
	pasted := false
	b.onKeys = func(_ context.Context, ks []string) error {
		if ks[0] == "Enter" {
			t.Fatal("unsettled Enter")
		}
		b.ansi = answerScreen("", 3, false)
		return nil
	}
	b.onText = func(_ context.Context, v string) error { pasted = true; return nil }
	b.onRead = func() {
		if pasted {
			v := "Te"
			if b.reads%2 == 0 {
				v = "Teal"
			}
			b.ansi = answerScreen(v, 3, false)
		}
	}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Reason != "answer_not_settled" || r.Outcome != "unconfirmed" {
		t.Fatal(r, e)
	}
}
