package input

import (
	"context"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"os"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) string {
	b, e := os.ReadFile("../../testdata/collie/claude/" + name + ".txt")
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}
func hashOf(ansi string) string {
	return profile.For("claude").Analyze(screen.Parse(ansi)).Dialog.Hash
}

// The option digit selects and advances a Claude wizard step. A trailing Enter
// would answer the next step.
func TestWizardOptionSendsDigitOnly(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	b.ansi = fixture(t, "wizard")
	b.onKeys = func(context.Context, []string) error { b.ansi = box(""); return nil }
	p := params("ask")
	p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(b.ansi)}
	p.Option = "2"
	r, e := s.Send(context.Background(), p)
	t.Logf("outcome=%+v keys=%v", r, b.keyCalls)
	if e != nil || len(b.keyCalls) != 1 || len(b.keyCalls[0]) != 1 || b.keyCalls[0][0] != "2" {
		t.Fatal("expected only the selected digit")
	}
}

// When the pointer is on "Type something.", refuse the option without typing.
func TestAskRefusesWhenPointerOnTextField(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	orig := fixture(t, "question")
	moved := strings.Replace(strings.Replace(orig, "\x1b[38;2;177;185;249m❯ ", "\x1b[38;2;177;185;249m  ", 1), "  \x1b[0m\x1b[38;2;153;153;153m4. Type something.", "❯ \x1b[0m\x1b[38;2;153;153;153m4. Type something.", 1)
	if moved == orig {
		t.Fatal("no edit")
	}
	b.ansi = moved
	b.onKeys = func(context.Context, []string) error { b.ansi = box(""); return nil }
	p := params("ask")
	p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(orig)}
	p.Option = "2"
	r, e := s.Send(context.Background(), p)
	t.Logf("outcome=%+v keys=%v", r, b.keyCalls)
	if e != nil || r.Outcome != "refused" || len(b.keyCalls) != 0 {
		t.Fatal("focused field must refuse without typing", r, e)
	}
}

// When the pointer is on plan feedback, refuse without typing into the field.
func TestAskRefusesWhenPointerOnPlanFeedbackField(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	orig := fixture(t, "plan")
	moved := strings.Replace(strings.Replace(orig, "\x1b[38;5;153m❯ ", "\x1b[38;5;153m  ", 1), "  \x1b[0m\x1b[38;5;246m3. Tell Claude what to change", "❯ \x1b[0m\x1b[38;5;246m3. Tell Claude what to change", 1)
	if moved == orig {
		t.Fatal("no edit")
	}
	b.ansi = moved
	b.onKeys = func(_ context.Context, k []string) error {
		b.ansi = strings.Replace(b.ansi, "3. Tell Claude what to change", "3. "+k[0], 1)
		return nil
	}
	p := params("ask")
	p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(orig)}
	p.Option = "2"
	r, e := s.Send(context.Background(), p)
	t.Logf("outcome=%+v keys=%v", r, b.keyCalls)
	if e != nil || r.Outcome != "refused" || len(b.keyCalls) != 0 {
		t.Fatal("plan feedback must refuse without typing", r, e)
	}
}

func TestTypedFieldsStayUnsupported(t *testing.T) {
	for _, name := range []string{"question", "plan"} {
		t.Run(name, func(t *testing.T) {
			s, b, _ := setup(t)
			b.agent.Status = "blocked"
			rows := screen.Parse(fixture(t, name)).Text()
			placeholder := "Type something."
			n := "4"
			if name == "plan" {
				placeholder = "Tell Claude what to change"
				n = "3"
			}
			b.ansi = strings.ReplaceAll(strings.Join(rows, "\n"), placeholder, "unfinished desk answer")
			p := params("ask")
			p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(b.ansi)}
			p.Option = n
			r, e := s.Send(context.Background(), p)
			if e != nil || r.Outcome != "refused" || len(b.calls) != 0 {
				t.Fatal(r, e, b.calls)
			}
		})
	}
}
func TestFieldEditIsNotDelivery(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	b.ansi = strings.ReplaceAll(strings.Join(screen.Parse(fixture(t, "plan")).Text(), "\n"), "ctrl+g to edit in nano ·", "")
	p := params("ask")
	p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(b.ansi)}
	p.Option = "2"
	b.onKeys = func(context.Context, []string) error {
		b.ansi = strings.ReplaceAll(b.ansi, "Tell Claude what to change", "desk text changed")
		return nil
	}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Outcome != "unconfirmed" || len(b.keyCalls) != 1 {
		t.Fatal(r, e, b.keyCalls)
	}
}
func TestEditorFooterRefusesAsk(t *testing.T) {
	s, b, _ := setup(t)
	b.ansi = fixture(t, "question")
	b.ansi = strings.ReplaceAll(b.ansi, "Esc to cancel", "ctrl+g to edit in nano · Esc to cancel")
	p := params("ask")
	p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(b.ansi)}
	p.Option = "2"
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Outcome != "refused" || len(b.calls) != 0 {
		t.Fatal(r, e, b.calls)
	}
}

func TestFallbackKeysHaveExactAim(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Agent = "codex"
	b.agent.Status = "blocked"
	b.ansi = "unknown dialog"
	snap, e := screen.Read(context.Background(), b, b.agent, profile.For("codex"))
	if e != nil {
		t.Fatal(e)
	}
	p := params("keys")
	p.Agent = "codex"
	p.Exact = snap.Frame.DialogExact
	p.Keys = []string{"Down"}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Outcome != "delivered" || len(b.keyCalls) != 1 || r.Frame == nil || r.Frame.DialogExact != snap.Frame.Hash {
		t.Fatal(r, e, b.keyCalls)
	}
}

func TestUnparsedFieldEditIsNotDelivery(t *testing.T) {
	s, b, _ := setup(t)
	b.agent.Status = "blocked"
	b.ansi = strings.ReplaceAll(strings.Join(screen.Parse(fixture(t, "plan")).Text(), "\n"), "ctrl+g to edit in nano ·", "")
	p := params("ask")
	p.Dialog = &coordapi.DialogAim{BlockSeq: 7, Hash: hashOf(b.ansi)}
	p.Option = "2"
	b.onKeys = func(context.Context, []string) error {
		b.ansi = strings.ReplaceAll(b.ansi, "Tell Claude what to change", "notes\n1. unfinished notes")
		return nil
	}
	r, e := s.Send(context.Background(), p)
	if e != nil || r.Outcome != "unconfirmed" {
		t.Fatal(r, e)
	}
}
