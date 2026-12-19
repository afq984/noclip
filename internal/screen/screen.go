package screen

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/herdrsock"
	"strings"
	"time"
)

type Dialog = coordapi.Dialog
type Option = coordapi.Option
type Paste struct {
	Lines, Chars int
	Fragment     string
}
type Input struct {
	Found, Empty bool
	Text         string
	Rows         [2]int
	Paste        *Paste
}
type AnswerField struct {
	N, Text string
	Focused bool
	Marked  bool
}
type Analysis struct {
	AnswerField *AnswerField `json:"-"`
	// Local-only evidence: a focused field cannot receive Ask digits, and edits to
	// that field are not proof of answering a dialog.
	FieldFocused  bool   `json:"-"`
	DialogReceipt string `json:"-"`
	Stable        string
	Volatile      []int
	Dialog        *Dialog
	Input         Input
}
type Profile interface {
	Name() string
	Analyze(Grid) Analysis
	PasteMatches(string, Paste) bool
	PasteMode() (bool, int)
}
type Backend interface {
	PaneGet(context.Context, string) (herdrsock.PaneInfo, error)
	PaneRead(context.Context, string, string, int) (string, error)
}
type Snapshot struct {
	Frame    coordapi.CFrame
	Analysis Analysis
	Text     Text
}

func Hash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:16]) }
func Stable(t Text, volatile []int) string {
	rows := append(Text{}, t...)
	for _, i := range volatile {
		if i >= 0 && i < len(rows) {
			rows[i] = ""
		}
	}
	return Hash(strings.Join(rows, "\n"))
}
func Read(ctx context.Context, b Backend, a herdrsock.AgentInfo, p Profile) (Snapshot, error) {
	pane, e := b.PaneGet(ctx, a.Pane)
	if e != nil {
		return Snapshot{}, e
	}
	source, lines := "visible", 0
	if pane.Scroll.Offset > 0 {
		source = "recent"
		lines = pane.Scroll.Rows
		if lines <= 0 {
			return Snapshot{}, fmt.Errorf("scrolled pane lacks viewport_rows")
		}
	}
	ansi, e := b.PaneRead(ctx, a.Pane, source, lines)
	if e != nil {
		return Snapshot{}, e
	}
	return Convert(a.Terminal, ansi, p, pane.Scroll.Offset > 0, a.Status), nil
}

// EffectiveDialog is the shared live-status policy for reads, watches and input.
func EffectiveDialog(status string, a Analysis, fullHash string) *Dialog {
	if a.Dialog != nil {
		return a.Dialog
	}
	if status == "blocked" {
		return &Dialog{Parsed: false, Hash: a.Stable, Exact: fullHash}
	}
	return nil
}

// Status is optional for pure captured-screen callers; live reads always pass it.
func Convert(terminal, ansi string, p Profile, scrolled bool, status ...string) Snapshot {
	g := Parse(ansi)
	t := g.Text()
	a := p.Analyze(g)
	f := coordapi.CFrame{Terminal: terminal, Stable: a.Stable, Scrolled: scrolled, At: time.Now().UnixMilli(), Styles: []coordapi.Style{{}}, Lines: make([][]coordapi.Run, len(g)), RowHashes: make([]string, len(g)), Analysis: coordapi.Analysis{Input: coordapi.Input{Found: a.Input.Found, Empty: a.Input.Empty}}}
	// Full and row hashes include styles. Hashing the canonical grid
	// observes color-only changes while different escape spellings remain equivalent.
	raw, _ := json.Marshal(gWire(g))
	f.Hash = Hash(string(raw))
	currentStatus := ""
	if len(status) > 0 {
		currentStatus = status[0]
	}
	a.Dialog = EffectiveDialog(currentStatus, a, f.Hash)
	ids := map[coordapi.Style]int{{}: 0}
	for i, row := range g {
		wire, _ := json.Marshal(gWire(Grid{row}))
		f.RowHashes[i] = Hash(string(wire))[:16]
		f.Lines[i] = []coordapi.Run{}
		for _, c := range row {
			id, ok := ids[c.style]
			if !ok {
				id = len(f.Styles)
				ids[c.style] = id
				f.Styles = append(f.Styles, c.style)
			}
			k := len(f.Lines[i]) - 1
			if k >= 0 && f.Lines[i][k].Style == id {
				f.Lines[i][k].Text += string(c.r)
			} else {
				f.Lines[i] = append(f.Lines[i], coordapi.Run{Text: string(c.r), Style: id})
			}
		}
	}
	if a.Dialog != nil {
		f.DialogExact = a.Dialog.Exact
		if a.Dialog.Parsed {
			f.Analysis.Dialog = copyDialog(a.Dialog)
		} else {
			f.Analysis.Dialog = &Dialog{Parsed: false, Hash: a.Dialog.Hash, Exact: a.Dialog.Exact, Rows: a.Dialog.Rows}
		}
	}
	return Snapshot{Frame: f, Analysis: a, Text: t}
}
func gWire(g Grid) any {
	out := make([][]any, len(g))
	for i, row := range g {
		out[i] = []any{}
		for _, c := range row {
			out[i] = append(out[i], []any{string(c.r), c.style})
		}
	}
	return out
}

// copyDialog returns a copy that shares no option slice with d.
func copyDialog(d *Dialog) *Dialog {
	v := *d
	v.Options = append([]Option{}, d.Options...)
	return &v
}
