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
