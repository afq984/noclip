package adapter

import (
	"testing"
	"time"

	t "github.com/afq984/noclip/internal/transcript"
)

// Of the end of a file the last turn's tool counts, and the last message of any turn.
func TestLast(tt *testing.T) {
	at := func(n int64) time.Time { return time.Unix(n, 0) }
	prompt := func(source string) t.Event { return t.Event{TS: at(3), User: &t.UserMsg{Source: source}} }
	call := func(id, path string) t.Event {
		return t.Event{TS: at(2), Call: &t.ToolCall{CallID: id, Name: "edit_file", Label: "Edit", Path: path}}
	}
	text := t.Event{TS: at(1), Text: &t.Text{Clip: t.Clip{Text: "\nAll done.\nMore."}}}
	for _, tc := range []struct {
		name   string
		events []t.Event
		want   Activity
		at     int64
	}{
		{"in a turn", []t.Event{prompt("prompt"), text, call("a", "/w/a.go"), call("b", "/v/b.go")}, Activity{Step: "Edit /v/b.go", Reply: "All done."}, 3},
		{"a new turn", []t.Event{text, call("a", "/w/a.go"), prompt("prompt")}, Activity{Reply: "All done."}, 3},
		{"not a turn", []t.Event{call("a", "/w/a.go"), prompt("system")}, Activity{Step: "Edit a.go"}, 3},
		{"blank", []t.Event{text, {TS: at(4), Text: &t.Text{Clip: t.Clip{Text: " \n"}}}}, Activity{Reply: "All done."}, 4},
	} {
		got, when, calls := Last(tc.events, "/w")
		if got != tc.want || when != at(tc.at) || tc.name == "in a turn" && (len(calls) != 2 || calls["a"] != at(2)) {
			tt.Error(tc.name, "gives", got, when, calls)
		}
	}
}
