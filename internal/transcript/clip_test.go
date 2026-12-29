package transcript

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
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

// A plan and what the user said about it are cut like an agent's text and a user's,
// and their handles find them whole.
func TestTrimPlan(t *testing.T) {
	long := strings.Repeat("α", 18000)
	events := []Event{{Kind: "call", Call: &ToolCall{Proposal: NewProposal(long)}}, {Kind: "result", Result: &ToolResult{Approved: NewProposal(long)}},
		{Kind: "result", Result: &ToolResult{Said: &Clip{Text: long}}}}
	cut := Copy(events)
	Trim(cut, "key", "0123456789abcdef")
	for i, c := range []struct {
		clip Clip
		max  int
	}{{cut[0].Call.Proposal.Clip, 16 << 10}, {cut[1].Result.Approved.Clip, 16 << 10}, {*cut[2].Result.Said, 4 << 10}} {
		if len(c.clip.Text) > c.max || len(c.clip.Text) < c.max-4 || c.clip.More == nil {
			t.Fatalf("%d: %d bytes, %v", i, len(c.clip.Text), c.clip.More)
		}
		h, err := ParseHandle(c.clip.More.Handle)
		if text, _, ok := Field(events[i], h.Field); err != nil || !ok || text != long {
			t.Errorf("%d: handle %q finds %d bytes, %v", i, c.clip.More.Handle, len(text), err)
		}
	}
	if cut[0].Call.Proposal.Sum != cut[1].Result.Approved.Sum || NewProposal(long+"\n").Sum != cut[0].Call.Proposal.Sum || NewProposal(long+"β").Sum == cut[0].Call.Proposal.Sum {
		t.Error("the sums don't tell the same text from another")
	}
}

// A question that couldn't be passed on is there in full, as is what the agent left out, and a
// command is cut.
func TestTrimAsked(t *testing.T) {
	for what, whole := range map[string]bool{"question": true, "server": true, "command": false} {
		events := []Event{{Kind: "notice", Notice: &Notice{Code: "refused", Clip: Clip{Text: strings.Repeat("word ", 1000)}, Asked: &Asked{What: what}}}}
		if Trim(events, "key", "0123456789abcdef"); (events[0].Notice.More == nil) != whole {
			t.Errorf("a %s has %d bytes", what, len(events[0].Notice.Text))
		}
	}
	events := []Event{{Kind: "notice", Notice: &Notice{Code: "left-out", Clip: Clip{Text: strings.Repeat("word ", 1000)}, LeftOut: &LeftOut{}}}}
	if Trim(events, "key", "0123456789abcdef"); events[0].Notice.More != nil {
		t.Error("what was left out has", len(events[0].Notice.Text), "bytes")
	}
}

// Cutting a copy leaves the original whole, for every kind of event.

// Copy names each field that it copies. A new field that can be shared is found
// here: copy it if anything that cuts a preview changes it, or list it.
func TestCopy(t *testing.T) {
	shared := []string{"Boundary", "Call.Channel", "Call.Diff.Files.Hunks", "Call.Diff.Files.More", "Call.Plan", "Call.Questions", "Call.Range",
		"Notice.Asked", "Notice.LeftOut",
		"Result.Answers", "Result.Channel", "Result.Diff.Files.Hunks", "Result.Diff.Files.More", "Result.Exit", "Result.Images.At", "Result.Presented",
		"Text.BoxLinks.Seen", "Text.Links.Seen",
		"Unknown", "User.Comments", "User.From", "User.Images", "User.Parts", "User.Sends"}
	for _, more := range []bool{true, false} { // whether the parser has cut the texts already
		var events, want [1]Event
		fill(reflect.ValueOf(&events).Elem(), more)
		fill(reflect.ValueOf(&want).Elem(), more)
		copied := Copy(events[:])
		if !reflect.DeepEqual(copied, want[:]) {
			t.Fatal("a copy differs")
		}
		got := common(reflect.ValueOf(copied[0]), reflect.ValueOf(events[0]), "")
		slices.Sort(got)
		if want := slices.DeleteFunc(slices.Clone(shared), func(s string) bool { return !more && strings.HasSuffix(s, "More") }); !slices.Equal(got, want) {
			t.Errorf("a copy shares %q, want %q", got, want)
		}
		Trim(copied, "key", "0123456789abcdef")
		if !reflect.DeepEqual(events, want) {
			t.Error("cutting a copy changed the events")
		}
		if reflect.DeepEqual(copied, want[:]) {
			t.Error("nothing was cut")
		}
	}
	if Copy(nil) != nil {
		t.Error("a copy of nothing")
	}
}

// fill sets every field to something, texts to long ones. Without more it
// leaves each More empty.
func fill(v reflect.Value, more bool) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(strings.Repeat("line\n", 5000))
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Pointer:
		if more || v.Type() != reflect.TypeFor[*More]() {
			v.Set(reflect.New(v.Type().Elem()))
			fill(v.Elem(), more)
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		fallthrough
	case reflect.Array:
		for i := range v.Len() {
			fill(v.Index(i), more)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type() != reflect.TypeFor[time.Time]() {
				fill(v.Field(i), more)
			}
		}
	default:
		panic("a new kind of field: " + v.Type().String())
	}
}

// common names what a and b both point to. An embedded struct has no name.
func common(a, b reflect.Value, name string) (out []string) {
	switch a.Kind() {
	case reflect.Pointer:
		if a.IsNil() {
			return nil
		}
		if a.Pointer() == b.Pointer() {
			return []string{name}
		}
		return common(a.Elem(), b.Elem(), name)
	case reflect.Slice:
		if a.Pointer() == b.Pointer() {
			return []string{name}
		}
		return common(a.Index(0), b.Index(0), name)
	case reflect.Struct:
		for i := range a.NumField() {
			f := a.Type().Field(i)
			if f.Type == reflect.TypeFor[time.Time]() {
				continue
			}
			field := name
			if !f.Anonymous {
				field = strings.TrimPrefix(name+"."+f.Name, ".")
			}
			out = append(out, common(a.Field(i), b.Field(i), field)...)
		}
	}
	return out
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
