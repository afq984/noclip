package screen_test

import (
	"context"
	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"os"
	"strings"
	"testing"
)

func frameText(s screen.Snapshot) string {
	var b strings.Builder
	for _, row := range s.Frame.Lines {
		for _, r := range row {
			b.WriteString(r.Text)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// Redact the entire secret across a hard wrap inside a dialog body.
func TestWrappedSecretTailRedacted(t *testing.T) {
	key := "sk-ant-api03-" + strings.Repeat("A", 40) + strings.Repeat("Z", 60)
	first := "   curl -H 'x-api-key: " + key[:57]
	second := "   " + key[57:] + "' https://api.anthropic.com/v1/models"
	rule := strings.Repeat("─", len([]rune(first)))
	text := rule + "\n Bash command\n\n" + first + "\n" + second + "\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel"
	s := screen.Convert("t", text, profile.For("claude"), false)
	out := frameText(s)
	t.Log(out)
	if strings.Contains(out, strings.Repeat("Z", 30)) {
		t.Error("secret tail unredacted in frame lines")
	}
	if d := s.Frame.Analysis.Dialog; d != nil && strings.Contains(d.Subject, strings.Repeat("Z", 30)) {
		t.Error("secret tail unredacted in dialog subject")
	}
}

// Use the full-screen hash as the exact aim when the profile cannot parse a blocked screen.
func TestFallbackDialogSetsDialogExact(t *testing.T) {
	b, e := os.ReadFile("../../testdata/collie/codex/notes.txt")
	if e != nil {
		t.Fatal(e)
	}
	s, e := screen.Read(context.Background(), stubBackend{ansi: string(b)}, herdrsock.AgentInfo{Terminal: "t", Pane: "p", Agent: "codex", Status: "blocked"}, profile.For("codex"))
	if e != nil {
		t.Fatal(e)
	}
	t.Logf("dialog=%v dialogExact=%q hash=%q", s.Frame.Analysis.Dialog, s.Frame.DialogExact, s.Frame.Hash)
	if s.Frame.DialogExact == "" {
		t.Error("no exact aim available for fallback dialog")
	}
}

type stubBackend struct{ ansi string }

func (stubBackend) PaneGet(context.Context, string) (herdrsock.PaneInfo, error) {
	return herdrsock.PaneInfo{}, nil
}
func (b stubBackend) PaneRead(context.Context, string, string, int) (string, error) {
	return b.ansi, nil
}

func TestWrappedSecretPropagation(t *testing.T) {
	for _, wideRule := range []int{60, 140} {
		text := strings.Repeat("─", wideRule) + "\n   sk-ant-" + strings.Repeat("A", 35) + "\n   " + strings.Repeat("Z", 32) + "\n      " + strings.Repeat("Q", 25) + " tail"
		s := screen.Convert("t", text, profile.For("generic"), false)
		out := frameText(s)
		if strings.Contains(out, strings.Repeat("Z", 8)) || strings.Contains(out, strings.Repeat("Q", 8)) {
			t.Fatal("continued secret leaked", out)
		}
		rows := strings.Split(text, "\n")
		for i, row := range s.Frame.Lines {
			var safe strings.Builder
			for _, r := range row {
				safe.WriteString(r.Text)
			}
			if len([]rune(safe.String())) != len([]rune(rows[i])) {
				t.Fatal("redaction moved columns")
			}
		}
	}
}
