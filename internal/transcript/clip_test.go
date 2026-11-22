package transcript

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTrimmingLimits(t *testing.T) {
	long := strings.Repeat("α", 18000)
	events := []Event{{Kind: "user", User: &UserMsg{Clip: Clip{Text: long}}}, {Kind: "text", Text: &Text{Clip: Clip{Text: long}}}, {Kind: "thinking", Thinking: &Thinking{Clip: Clip{Text: long}}}, {Kind: "call", Call: &ToolCall{Command: &Clip{Text: long}, Agent: &AgentRef{Prompt: &Clip{Text: long}}}}, {Kind: "result", Result: &ToolResult{Clip: Clip{Text: strings.Repeat("line\n", 100)}}}, {Kind: "notice", Notice: &Notice{Code: "summary", Clip: Clip{Text: long}}}, {Kind: "task", Task: &TaskUpdate{Clip: Clip{Text: long}}}, {Kind: "notice", Notice: &Notice{Code: "background", Clip: Clip{Text: long}}}}
	for i := range events {
		events[i].ID = EventID{0, i}
	}
	Trim(events, "key", "0123456789abcdef")
	for _, tc := range []struct {
		clip Clip
		max  int
	}{{events[0].User.Clip, 4096}, {events[1].Text.Clip, 16384}, {*events[3].Call.Command, 2048}, {events[6].Task.Clip, 1024}, {events[7].Notice.Clip, 1024}} {
		if tc.clip.More == nil || len(tc.clip.Text) > tc.max || !utf8.ValidString(tc.clip.Text) {
			t.Fatal(tc)
		}
	}
	if utf8.RuneCountInString(events[2].Thinking.Text) != 280 || utf8.RuneCountInString(events[3].Call.Agent.Prompt.Text) != 280 || utf8.RuneCountInString(events[5].Notice.Text) != 280 {
		t.Fatal("char limit")
	}
	r := events[4].Result
	if r.More == nil || Lines(r.Text) > 20 || Lines(r.More.Tail) > 20 || len(r.Text) > 2048 || len(r.More.Tail) > 2048 {
		t.Fatal(r)
	}
}
func TestDiffCaps(t *testing.T) {
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = "+x"
	}
	for _, tc := range []struct {
		op   string
		want int
	}{{"write", 40}, {"modify", 120}} {
		d := &Diff{Files: []FileDiff{{Op: tc.op, Hunks: []Hunk{{Lines: lines}}}}}
		trimDiff(d, "handle")
		if len(d.Files[0].Hunks[0].Lines) != tc.want || d.Files[0].More == nil {
			t.Fatal(d)
		}
	}
}
func TestPastesANSI(t *testing.T) {
	if StripANSI("\x1b[31mred\x1b[0m") != "red" {
		t.Fatal("ansi")
	}
	if OneLine(strings.Repeat("α", 300)) != strings.Repeat("α", 200) {
		t.Fatal("title limit")
	}
}
