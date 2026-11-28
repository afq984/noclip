package hub

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/transcript"
)

// AskFromCoordinator deliberately removes machine-only navigation fields and
// translates isDefault to the phone's def key. Episode fields are minted by state.
func AskFromCoordinator(d *coordapi.Dialog) *Dialog {
	if d == nil {
		return nil
	}
	out := &Dialog{ApprovalMatch: d.ApprovalMatch, Hash: d.Hash, Exact: d.Exact, Kind: d.Kind, Parsed: d.Parsed, Title: d.Title, Subject: d.Subject, Question: d.Question, FooterKeys: append([]string{}, d.FooterKeys...), Multi: d.Multi, CallID: d.CallID, Options: []Option{}}
	for _, o := range d.Options {
		out.Options = append(out.Options, Option{N: o.N, Key: o.Key, Label: o.Label, Hint: o.Hint, Role: optionRole(o), ScreenRole: o.Role, Def: o.Def, NeedsText: o.NeedsText})
	}
	return out
}

// ValidMachineID reports whether an ID fits in a single URL path segment and
// can be used unescaped in hub keys such as machine/terminal and push tags.
func ValidMachineID(id string) bool { return validPathID(id) }

// ValidTerminalID uses the same alphabet as machine IDs.
func ValidTerminalID(id string) bool { return validPathID(id) }

func validPathID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' ||
			r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-')
	})
}

func AgentFromCoordinator(m string, a coordapi.CAgent) (Agent, error) {
	if !ValidTerminalID(a.Terminal) {
		return Agent{}, errors.New("invalid terminal ID")
	}
	var line2 json.RawMessage
	if a.Line2 != nil {
		line2, _ = json.Marshal(a.Line2)
	}
	out := Agent{Line2: line2, AgentName: a.AgentName, PaneLabel: a.PaneLabel, Pane: a.Pane, M: m, Term: a.Terminal, Kind: a.Agent, AgyMode: a.AgyMode, CodexMode: a.CodexMode, Label: a.Label, Title: a.Title, Cwd: a.CWD, Status: a.Status, StateSeq: int64(a.StateSeq), CompletionSeq: int64(a.CompletionSeq), Ask: AskFromCoordinator(a.Dialog)}
	out.Transcript = transcript.SupportsAgent(a.Agent)
	out.ScreenCheck, out.ScreenClear = a.ScreenCheck, a.ScreenClear
	if a.Process != nil {
		out.Process = *a.Process
	}
	if a.Conv != nil && a.Conv.Key != "" {
		out.Conv = &Conv{Key: a.Conv.Key, Liveness: a.Conv.Liveness}
	}
	return out, nil
}

// FrameFromCoordinator maps the coordinator's semantic style names to the compact
// client style table. Hashes still describe the coordinator's single original read.
func FrameFromCoordinator(f coordapi.CFrame) Frame {
	styles := make([]map[string]any, 0, len(f.Styles))
	color := func(v string) any {
		if n, e := strconv.Atoi(v); e == nil {
			return n
		}
		return v
	}
	for _, s := range f.Styles {
		m := map[string]any{}
		if s.FG != "" {
			m["fg"] = color(s.FG)
		}
		if s.BG != "" {
			m["bg"] = color(s.BG)
		}
		for k, on := range map[string]bool{"b": s.Bold, "d": s.Dim, "i": s.Italic, "u": s.Underline, "r": s.Reverse, "s": s.Strike} {
			if on {
				m[k] = 1
			}
		}
		styles = append(styles, m)
	}
	rawStyles, _ := json.Marshal(styles)
	lines := make([]json.RawMessage, 0, len(f.Lines))
	for _, line := range f.Lines {
		b, _ := json.Marshal(line)
		lines = append(lines, b)
	}
	return Frame{Terminal: f.Terminal, Hash: f.Hash, Stable: f.Stable, DialogExact: f.DialogExact, Scrolled: f.Scrolled, At: f.At, Styles: rawStyles, Lines: lines, RowHashes: append([]string{}, f.RowHashes...)}
}

func optionRole(o coordapi.Option) string {
	switch o.Role {
	case "approve_once":
		return "approve"
	case "reject":
		return "deny"
	case "choose":
		if o.Label == "Submit answers" {
			return "submit"
		}
		return "answer"
	case "approve", "approve_always", "deny", "deny_feedback", "answer", "submit", "other":
		return o.Role
	default:
		return "other"
	}
}
