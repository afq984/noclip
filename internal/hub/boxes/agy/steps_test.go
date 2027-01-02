package agy

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript"
)

func readStep(t *testing.T, s Stored, idx int64) record {
	t.Helper()
	b, err := s.copy(t.Context(), idx, idx+1)
	if err != nil || len(b.Rows) != 1 {
		t.Fatalf("step %d: %v", idx, err)
	}
	return b.Rows[0]
}

func TestRecordedSteps(t *testing.T) {
	s, db := database(t, "schema", "steps")
	stepAt := func(i int64) step { return readStep(t, s, i).decode(true) }
	b, err := s.copy(t.Context(), 0, endStep)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range b.Rows {
		got := r.decode(true)
		if len(got.Events) == 0 || got.active || got.Writing {
			t.Errorf("step %d: %+v", r.Idx, got)
		}
		for _, ev := range got.Events {
			if n := ev.Notice; n != nil && n.Code != "system" && n.Code != "cut-off" && n.Code != "interrupted" && n.Code != "failed" {
				t.Errorf("%d: %+v", r.Idx, n)
			}
		}
	}
	u := stepAt(0).Events[0].User
	if u.Text != "same-input" || u.From == nil || u.From.Name != "" || u.Sends != nil {
		t.Fatal(u)
	}
	reply := stepAt(1)
	if len(reply.Events) != 2 || reply.Events[0].Thinking.Text != "thought-A" || reply.Events[1].Text.Text != "start-A end-A" {
		t.Fatal(reply)
	}
	plan, tool := stepAt(3), stepAt(4)
	if len(plan.Events) != 1 || plan.Events[0].Text.Text != "before-command" || len(tool.Events) != 2 {
		t.Fatal(plan, tool)
	}
	c, r := tool.Events[0].Call, tool.Events[1].Result
	if c.Name != "run_command" || c.Command.Text != "printf cmd-output" || c.CallID != r.CallID || r.Status != "ok" || !strings.HasSuffix(r.Text, "cmd-output") {
		t.Fatal(c, r)
	}
	if stepAt(7).Events[0].Boundary.Type != "compaction" || !strings.HasPrefix(stepAt(11).Events[0].Notice.Text, "[Notice]") {
		t.Fatal("missing boundary or system notice")
	}
	if n := stepAt(18).Events[0].Notice; n.Code != "failed" || !strings.HasPrefix(n.Text, "agent executor error") || len(n.Text) > 250 {
		t.Fatal(n)
	}
	cut := stepAt(14).Events
	if len(cut) != 2 || cut[0].Text.Text != "cancel-cut" || cut[1].Notice.Code != "interrupted" {
		t.Fatal(cut)
	}
	if stepAt(22).Events[1].Notice.Code != "cut-off" {
		t.Fatal("resumed after kill")
	}
	fixture(t, db, "partial", "killed")
	for _, idx := range []int64{14, 22} {
		r := readStep(t, s, idx)
		live, dead := r.decode(true), r.decode(false)
		if !live.Writing || !live.active || dead.active || dead.Writing || dead.Events[1].Notice.Code != "cut-off" || live.Events[0].Text.Text != dead.Events[0].Text.Text {
			t.Fatal(live, dead)
		}
	}
}

func TestTools(t *testing.T) {
	for _, tc := range []struct{ first, last, output string }{
		{"question", "answered", "A1: same-input"}, {"background", "finished", "finished"},
	} {
		s, db := database(t, "schema", tc.first)
		if len(readStep(t, s, 1).decode(true).Events) != 0 {
			t.Error("duplicate planner call")
		}
		pending := readStep(t, s, 2).decode(true)
		if !pending.active || len(pending.Events) != 1 {
			t.Fatal(pending)
		}
		call := pending.Events[0].Call
		if tc.first == "question" {
			q := call.Questions[0]
			if q.Question != "Which color?" || q.Options[1].Label != "Green" {
				t.Fatal(q)
			}
		}
		fixture(t, db, tc.last)
		got := readStep(t, s, 2).decode(true)
		if got.active || len(got.Events) != 2 || got.Events[1].Result.CallID != call.CallID || !strings.HasSuffix(got.Events[1].Result.Text, tc.output) {
			t.Fatal(got)
		}
		answers := got.Events[1].Result.Answers
		if tc.first != "question" && answers != nil || tc.first == "question" && !slices.Equal(answers, []transcript.QA{{Question: "Which color?", Answer: "same-input"}}) {
			t.Error(tc.first, answers)
		}
	}
}

// The arguments are 1.6.4's.
func TestCallsAreSaidInWords(t *testing.T) {
	for _, tc := range []struct{ name, args, want string }{
		{"run_command", `{"CommandLine":"make test","WaitMsBeforeAsync":500,"toolSummary":"Tests"}`, "exec|Command||make test|"},
		{"run_command", `{"Action":{},"CommandLine":"make","Path":7}`, "exec|Command||make|"},
		{"read_file", `{"EndLine":20,"Path":"/w/a.go","StartLine":3}`, `other|Read|/w/a.go||{"EndLine":20,"Path":"/w/a.go","StartLine":3}`},
		{"write_file", `{"Content":"x","Path":"/w/b"}`, `other|Write|/w/b||{"Content":"x","Path":"/w/b"}`},
		{"edit_file", `{"Edits":[],"Path":"/w/c"}`, `other|Edit|/w/c||{"Edits":[],"Path":"/w/c"}`},
		{"search_web", `{"domain":"example.com","query":"bazel  cache"}`, "other|Web search|||bazel cache"},
		{"invoke_subagent", `{"Prompt":"Look at a.go","Role":"Reviewer","TypeName":"research"}`, "other|Agent|||Reviewer"},
		{"send_message", `{"Message":"Go on","Recipient":"r"}`, "other|Message to agent|||Go on"},
		{"manage_task", `{"Action":"list"}`, "other|Background command|||list"},
		{"new_tool", `{"Path":"/w/d"}`, `other||||{"Path":"/w/d"}`},
		{"read_file", `{"Path":7}`, `other|Read|||{"Path":7}`},
	} {
		c := call("id", tc.name, []byte(tc.args))
		if c == nil || c.Name != tc.name {
			t.Fatal(tc.name, c)
		}
		command := ""
		if c.Command != nil {
			command = c.Command.Text
		}
		if got := strings.Join([]string{c.Tool, c.Label, c.Path, command, c.Title}, "|"); got != tc.want {
			t.Errorf("%s is %s, want %s", tc.name, got, tc.want)
		}
	}
	if c := call("id", "invoke_subagent", []byte(`{"Prompt":"Look at a.go","Role":"Reviewer"}`)); c.Agent.Prompt.Text != "Look at a.go" {
		t.Error(c.Agent)
	}
}

func TestActivityOf(t *testing.T) {
	frame := func(rest string) []byte { return []byte(`{"params":{"update":{"toolCallId":"c",` + rest + `}}}`) }
	for _, tc := range []struct {
		l    adapter.Live
		want string
	}{
		{adapter.Live{Type: "tool_call", Frame: frame(`"name":"run_command","rawInput":{"CommandLine":"make test\necho"}`)}, "make test"},
		{adapter.Live{Type: "tool_call", Frame: frame(`"name":"edit_file","rawInput":{"Path":"/w/docs/a.md"}`)}, "Edit docs/a.md"},
		{adapter.Live{Type: "tool_call", Frame: frame(`"name":"search_web","rawInput":{"query":"bazel"}`)}, "Web search bazel"},
		{adapter.Live{Type: "tool_call", Frame: frame(`"name":"new_tool"`)}, ""},
		{adapter.Live{Type: "tool_call", Unrecognized: true, Frame: frame(`"name":"new_tool","rawInput":{}`)}, ""},
		{adapter.Live{Type: "tool_call_update", Frame: frame(`"name":"run_command","rawInput":{"CommandLine":"make"}`)}, ""},
		{adapter.Live{Type: "agent_message_chunk", Frame: frame(`"content":{"type":"text","text":"All"}`)}, ""},
	} {
		if got := ActivityOf(tc.l, "/w"); got != (adapter.Activity{Step: tc.want}) {
			t.Errorf("%s gives %+v, want %q", tc.l.Frame, got, tc.want)
		}
	}
}

// printed is a call of the conversation "answered", with another output.
func printed(t *testing.T, text string) record {
	t.Helper()
	s, _ := database(t, "schema", "answered")
	r, n := readStep(t, s, 2), byte(len(text))
	head, _, ok := bytes.Cut(r.Body, []byte{0xe2, 0x08}) // field 140, the output
	if !ok || n > 100 {
		t.Fatal("no output")
	}
	r.Body = append(append(bytes.Clone(head), 0xe2, 0x08, n+4, 18, n+2, 10, n), text...)
	return r
}

func TestAnswer(t *testing.T) {
	for text, want := range map[string]string{
		"A1: Blue.\nOr green.": "Blue.\nOr green.", "Duration: 1m45s\nA1: Blue.": "Blue.", // both of 1.6.4
		"A1: Duration: 1s\nA1: Blue.": "Duration: 1s\nA1: Blue.", "Duration: long": "Duration: long",
	} {
		got := printed(t, text).decode(true).Events
		if len(got) != 2 || len(got[1].Result.Answers) != 1 || got[1].Result.Answers[0].Answer != want {
			t.Errorf("%q: %+v", text, got)
		}
	}
}

// Tools that failed, made from a question that was answered.
func TestFailedTool(t *testing.T) {
	for _, tc := range []struct{ printed, why, text string }{{"x", "no", "x"}, {"", "no", "no"}, {"", interrupted, ""}} {
		r := printed(t, tc.printed)
		r.Status, r.Detail = 7, append([]byte{18, byte(len(tc.why))}, tc.why...)
		r.Body[4] = 7 // the status again
		got := r.decode(true).Events
		if len(got) < 2 || got[1].Result == nil || got[1].Result.Status != "error" || got[1].Result.Text != tc.text || got[1].Result.Answers != nil {
			t.Errorf("%+v: %+v", tc, got)
		}
	}
}

// What a request asked for, as 1.6.4 sent it.
func TestReadRefused(t *testing.T) {
	const call = `"params":{"toolCall":{"toolCallId":"a","kind":"%s","title":"make"}}}`
	for kind, what := range map[string]string{"execute": "command", "edit": "files", "delete": "files", "move": "files", "read": "access", "": "access"} {
		if id, r := ReadRefused(fmt.Appendf(nil, `{`+call, kind)); id != "a" || r != (Refused{what, "make"}) {
			t.Error(kind, id, r)
		}
	}
	for _, other := range []string{fmt.Sprintf(`{"foreign":true,`+call, "execute"), `{"paramsPreview":"{"}`, `{`} {
		if id, _ := ReadRefused([]byte(other)); id != "" {
			t.Error(other, id)
		}
	}
}

// An error that it tries again after, and the one that ends the turn.
func TestErrorSteps(t *testing.T) {
	s, _ := database(t, "schema", "steps")
	r := readStep(t, s, 18)
	for said, want := range map[string]string{"API error (attempt 2): Error 429": "error", "agent executor error: Error 429": "failed"} {
		n := byte(len(said))
		r.Body = append([]byte{8, 17, 32, 3, 0xc2, 1, n + 4, 26, n + 2, 18, n}, said...)
		if got := r.decode(true).Events; len(got) != 1 || got[0].Notice == nil || got[0].Notice.Code != want || got[0].Notice.Text != said {
			t.Errorf("%s: %+v", want, got)
		}
	}
}

// Where Antigravity has a sentence for people, that is shown, as it is live.
func TestErrorSentence(t *testing.T) {
	s, _ := database(t, "schema", "steps")
	r := readStep(t, s, 18)
	for sentence, want := range map[string]string{
		"Authentication expired. Please log back in.": "Authentication expired. Please log back in.",
		"Agent execution terminated due to error.":    "agent executor error: 401",
	} {
		const detail = "agent executor error: 401"
		inner := append([]byte{10, byte(len(sentence))}, sentence...)
		inner = append(append(inner, 18, byte(len(detail))), detail...)
		r.Body = append([]byte{8, 17, 32, 3, 0xc2, 1, byte(len(inner) + 2), 26, byte(len(inner))}, inner...)
		if got := r.decode(true).Events; len(got) != 1 || got[0].Notice == nil || got[0].Notice.Code != "failed" || got[0].Notice.Text != want {
			t.Errorf("%s: %+v", want, got)
		}
	}
}

func TestDamagedStep(t *testing.T) {
	s, db := database(t, "schema", "steps")
	for _, edit := range []string{
		"step_payload=X'80'", "status=9", "step_type=9999", "step_format=1", "step_type='bad'",
		"metadata=zeroblob(5)", "error_details=X'00'", "step_payload=zeroblob(8400000)",
	} {
		fixture(t, db, "steps")
		execSQL(t, db, "UPDATE steps SET "+edit+" WHERE idx=1")
		b, err := s.copy(t.Context(), 0, 3)
		if err != nil || len(b.Rows) != 3 {
			t.Fatal(edit, err)
		}
		events := b.Rows[1].decode(true).Events
		if len(events) != 1 || events[0].Notice == nil || len(events[0].Notice.Text) > 100 || b.Rows[0].decode(true).Events[0].User == nil {
			t.Fatal(edit, events)
		}
	}
	for _, b := range [][]byte{{0}, {10, 255}, {9}, {10, 3, 1}, {13, 1}, {11}, bytes.Repeat([]byte{8, 1}, 1025), bytes.Repeat([]byte{255}, 20)} {
		if unpack(b) != nil {
			t.Fatal("malformed message", b[:min(len(b), 8)])
		}
	}
}

func TestRowTimeAndOptionalCopies(t *testing.T) {
	s, _ := database(t, "schema", "steps")
	r := readStep(t, s, 1)
	// metadata.1 is a protobuf Timestamp. Use an unrelated short row key.
	r.Metadata = []byte{10, 5, 8, 123, 16, 200, 1, 154, 2, 1, 'k'}
	r.Detail = []byte{18, 1, '!'}
	got := r.decode(true)
	if len(got.Events) != 3 || got.Events[1].Text.Text != "start-A end-A" || got.Events[2].Notice.Text != "!" {
		t.Fatal(got)
	}
	for _, e := range got.Events {
		if !e.TS.Equal(time.Unix(123, 200)) {
			t.Fatal(e.TS)
		}
	}
}

func TestStartingTool(t *testing.T) {
	s, _ := database(t, "schema", "background")
	r := readStep(t, s, 2)
	r.Status, r.Body[4] = 1, 1
	got := r.decode(true)
	if !got.active || len(got.Events) != 1 || got.Events[0].Call == nil {
		t.Fatal(got)
	}
}

func TestSystemNoticeKeepsFullText(t *testing.T) {
	s, _ := database(t, "schema", "steps")
	r := readStep(t, s, 11)
	msg := "Task id \"11111111-1111-4111-8111-111111111111/task-10\" was canceled with result:\n" +
		"Tool execution was canceled\n" +
		"Log: file:///home/user/.gemini/antigravity-cli/brain/11111111-1111-4111-8111-111111111111/.system_generated/tasks/task-10.log\n" +
		strings.Repeat("x", 1200)
	wireBytes := func(field uint64, data []byte) []byte {
		b := binary.AppendUvarint(nil, field<<3|2)
		b = binary.AppendUvarint(b, uint64(len(data)))
		return append(b, data...)
	}
	body := append([]byte{8, 101, 32, 3}, wireBytes(114, wireBytes(4, wireBytes(4, []byte(msg))))...)
	r.Kind, r.Status, r.Body = 101, 3, body
	got := r.decode(true).Events
	if len(got) != 1 || got[0].Notice == nil || got[0].Notice.Code != "system" || got[0].Notice.Text != msg {
		t.Fatalf("got %+v, want full %d-byte system notice", got, len(msg))
	}
}
