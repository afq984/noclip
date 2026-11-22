package profile

import (
	"github.com/afq984/noclip/internal/screen"
	"testing"
)

// Widening labels from other Claude Code versions must be approve_always.
func TestWideningRoles(t *testing.T) {
	for _, c := range []struct{ body, label string }{
		{"──────────\n Edit file\n a.txt\n Do you want to make this edit to a.txt?", "Yes, allow all edits during this session (shift+tab)"},
		{"──────────\n Read file\n Do you want to proceed?", "Yes, allow reading from Downloads/ during this session"},
		{"──────────\n Ready to code?\n Here is Claude's plan:\n Would you like to proceed?", "Yes, and auto-accept edits"},
		{"──────────\n Ready to code?\n Here is Claude's plan:\n Would you like to proceed?", "Yes, and bypass permissions"},
	} {
		text := c.body + "\n ❯ 1. Yes\n   2. " + c.label + "\n   3. No\n\n Esc to cancel"
		a := For("claude").Analyze(screen.Parse(text))
		if a.Dialog == nil || !a.Dialog.Parsed {
			t.Fatalf("not parsed: %q", c.label)
		}
		o := a.Dialog.Options[1]
		t.Logf("kind=%s label=%q role=%s", a.Dialog.Kind, o.Label, o.Role)
		if o.Role != "approve_always" {
			t.Errorf("one-tap widening: %q -> %s", o.Label, o.Role)
		}
	}
}

// A question containing "do you want to" still has the question role.
func TestQuestionContainingDoYouWantTo(t *testing.T) {
	text := "────────\n ☐ DB\n\n│ Do you want to use Postgres or SQLite?\n\n❯ 1. Postgres\n  2. SQLite\n  3. Type something.\n────────\n  4. Chat about this\n\nEnter to select · ↑/↓ to navigate · Esc to cancel"
	a := For("claude").Analyze(screen.Parse(text))
	if a.Dialog == nil {
		t.Fatal("nil")
	}
	t.Logf("kind=%s enter=%v", a.Dialog.Kind, a.Dialog.Enter)
	if a.Dialog.Kind != "question" {
		t.Errorf("AskUserQuestion classified as %s (Enter=%v)", a.Dialog.Kind, a.Dialog.Enter)
	}
}

func TestFieldPositionNeedsChatSeparator(t *testing.T) {
	text := "────────\n ☐ Topic\n│ Pick a topic?\n❯ 1. Work\n  2. Chat about this topic\n  3. unfinished desk answer\nEnter to select · ↑/↓ to navigate · Esc to cancel"
	a := For("claude").Analyze(screen.Parse(text))
	if a.Dialog == nil || !a.Dialog.Options[2].NeedsText || a.Dialog.Options[0].NeedsText {
		t.Fatal(a.Dialog)
	}
}
