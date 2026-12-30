package codex

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

func steerTurn(id, status string) string {
	method := "completed"
	if status == "inProgress" {
		method = "started"
	}
	return fmt.Sprintf(`{"method":"turn/%s","params":{"threadId":%q,"turn":{"id":%q,"status":%q}}}`+"\n", method, thread, id, status)
}

func steerItem(in, what, item string) string {
	return fmt.Sprintf(`{"method":"item/%s","params":{"threadId":%q,"turnId":"one","item":%s}}`+"\n", what, in, item)
}

// Codex takes a message into the open turn when it says so, whether it answers before or
// after that, and however the reads were cut. What the turn hasn't taken by its end it never
// does.
func TestSteer(t *testing.T) {
	begins, ends := steerTurn("one", "inProgress"), steerTurn("one", "completed")
	accepts := func(n int) string { return `{"id":"turn/steer:` + id(n) + `","result":{"turnId":"one"}}` + "\n" }
	takes := func(in string, n int) string {
		return steerItem(in, "started", `{"type":"userMessage","id":"u","clientId":"`+id(n)+`"}`)
	}
	refuses := `{"id":"turn/steer:` + id(3) + `","error":{"code":-32600,"message":"no active turn to steer"}}` + "\n"
	for name, c := range map[string]struct{ says, want string }{
		"taken":                  {begins + accepts(3) + takes(thread, 3) + ends, "turn receipt3 result"},
		"taken before it says":   {begins + takes(thread, 3) + accepts(3) + ends, "turn receipt3 result"},
		"taken, answered late":   {begins + takes(thread, 3) + ends + accepts(3), "turn result receipt3"},
		"refused":                {begins + refuses + ends, "turn untaken3 result"},
		"refused late":           {begins + ends + refuses, "turn result untaken3"},
		"accepted, not taken":    {begins + accepts(3) + ends, "turn untaken3 result"},
		"interrupted":            {begins + accepts(3) + steerTurn("one", "interrupted"), "turn untaken3 result"},
		"accepted late":          {begins + ends + accepts(3), "turn result untaken3"},
		"accepted a turn late":   {begins + ends + steerTurn("two", "inProgress") + accepts(3), "turn result turn untaken3"},
		"another message":        {begins + accepts(3) + takes(thread, 4) + ends, "turn untaken3 result"},
		"a subagent's":           {begins + accepts(3) + takes(id(9), 3) + ends, "turn untaken3 result"},
		"the next one isn't":     {begins + accepts(3) + takes(thread, 3) + accepts(4) + ends, "turn receipt3 untaken4 result"},
		"no turn of this prompt": {takes(thread, 3) + begins + ends, "turn result"},
	} {
		read := func(parts ...string) (got string) {
			var at adapter.Checkpoint
			var last adapter.Observation
			for _, part := range parts {
				out := decode(t, adapter.Input{Checkpoint: at, Session: thread, Stdout: []byte(part)})
				at = adapter.Checkpoint{Stdout: at.Stdout + out.Stdout, Version: out.Version, State: out.State}
				for _, o := range out.Observations {
					got += " " + o.Kind
					if o.Kind == "receipt" || o.Kind == "untaken" {
						got += strings.TrimLeft(o.Correlation[len(o.Correlation)-4:], "0")
					}
					if o.End == last.End && o.Ordinal != last.Ordinal+1 || o.End != last.End && o.Ordinal != 0 {
						t.Errorf("%s: %s is the %d. of its frame", name, o.Kind, o.Ordinal)
					}
					last = o
				}
			}
			return strings.TrimSpace(got)
		}
		if got := read(c.says); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
		if got := read(strings.SplitAfter(strings.TrimSuffix(c.says, "\n")+"\n", "\n")...); got != c.want {
			t.Errorf("%s, a line at a time: %s, want %s", name, got, c.want)
		}
	}
}

// A message goes into the turn once a step's tools have ended, and until the model begins
// its next one. Before the turn's last count there was no tool, and nothing goes in there.
func TestBetweenSteps(t *testing.T) {
	const counts = `{"method":"thread/tokenUsage/updated","params":{"threadId":"` + thread + `","turnId":"one"}}` + "\n"
	item := func(kind string) string { return steerItem(thread, "started", `{"type":"`+kind+`","id":"i"}`) }
	done := steerItem(thread, "completed", `{"type":"commandExecution","id":"i"}`)
	begins, says, runs := steerTurn("one", "inProgress"), item("agentMessage"), item("commandExecution")
	at := adapter.Checkpoint{Version: 1, State: []byte(`{"Thread":"` + thread + `","Tail":null}`)} // of a hub that noted none of it
	for i, c := range []struct {
		says string
		want bool
	}{
		{begins, false}, {counts, false}, {says, false}, {runs, false}, {done, false}, {counts, true}, {counts, true},
		{item("userMessage"), true}, {says, false}, {counts, false},
		{item("fileChange"), false}, {counts, true}, {item("reasoning"), false}, {item("mcpToolCall"), false}, {counts, true}, {runs, false},
		{strings.Replace(counts, thread, id(9), 1), false}, {counts, true}, {steerTurn("one", "completed"), false},
		{counts, false}, {runs + counts, true}, {steerTurn("two", "inProgress"), false},
		{runs + steerTurn("two", "completed") + steerTurn("three", "inProgress") + counts, false},
	} {
		out := decode(t, adapter.Input{Checkpoint: at, Stdout: []byte(c.says)})
		at.Stdout, at.State = at.Stdout+out.Stdout, out.State
		if got := BetweenSteps(at.State); got != c.want {
			t.Errorf("%d: %v after %s", i, got, c.says)
		}
	}
	if BetweenSteps(nil) || BetweenSteps([]byte("?")) {
		t.Error("a process that hasn't said anything is between two steps")
	}
}

func TestSteerLine(t *testing.T) {
	const text = "line one\n\"line two\" & <三>"
	line, err := SteerLine(id(1), thread, "one", text, nil)
	said, _ := json.Marshal(object{"type": "text", "text": text, "text_elements": []any{}})
	want := `{"id":"turn/steer:` + id(1) + `","method":"turn/steer","params":{"clientUserMessageId":"` + id(1) + `","expectedTurnId":"one","input":[` + string(said) + `],"threadId":"` + thread + `"}}` + "\n"
	var got, wanted any
	if err != nil || line.ID != id(1) || json.Unmarshal(line.Bytes, &got) != nil || json.Unmarshal([]byte(want), &wanted) != nil || wire(t, got) != wire(t, wanted) || strings.Count(string(line.Bytes), "\n") != 1 {
		t.Errorf("%s (%v), want %s", line.Bytes, err, want)
	}
	prompt, err := PromptLine(id(1), thread, text, nil, "", "")
	if err != nil || !Steers(line.Bytes) || Steers(prompt.Bytes) || Steers(nil) || PromptText(line.Bytes) != text || PromptText(prompt.Bytes) != text {
		t.Error("a line isn't known for what it is", err)
	}
	for name, bad := range map[string][4]string{"line": {"1", thread, "one", "a"}, "thread": {id(1), "", "one", "a"}, "turn": {id(1), thread, "", "a"},
		"long turn": {id(1), thread, strings.Repeat("x", maxID+1), "a"}, "text": {id(1), thread, "one", ""}, "bytes": {id(1), thread, "one", "\xff"}} {
		if _, err := SteerLine(bad[0], bad[1], bad[2], bad[3], nil); err == nil {
			t.Error("makes a line without a good", name)
		}
	}
}

// The file of a thread says whether a turn took a message, also if the thread went on after
// that. A row that only quotes one says nothing, and neither does a file without the turn.
func TestTook(t *testing.T) {
	home := t.TempDir()
	started := func(turn string) string {
		return `{"type":"event_msg","payload":{"type":"task_started","turn_id":"` + turn + `"}}` + "\n"
	}
	has := func(turn string, n int) string {
		return strings.Replace(fmt.Sprintf(completedRow, id(n)), `"turn_id":"a"`, `"turn_id":"`+turn+`"`, 1)
	}
	quotes := filedMessage("m", `"client_id":"`+id(3)+`" and "type":"task_started"`) +
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"b","item":{"type":"McpToolCall","id":"c","result":` +
		`{"structured_content":{"type":"task_started","turn_id":"b","client_id":"` + id(3) + `"}}}}}` + "\n"
	many := strings.Repeat(callRow+fmt.Sprintf(commandRow, strings.Repeat("x", 9000))+outputRow, 40)
	filed := func(turn string) string {
		return strings.Replace(promptRow, `"turn_id":"a"`, `"turn_id":"`+turn+`"`, 1)
	}
	line, err := SteerLine(id(3), thread, "b", "Again", nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		file        string
		want, tells bool
	}{
		"taken":                 {started("b") + many + has("b", 3) + many, true, true},
		"not taken":             {started("a") + started("b") + has("b", 1) + many, false, true},
		"quoted":                {started("b") + quotes, false, true},
		"taken and quoted":      {started("b") + has("b", 3) + quotes, true, true},
		"taken, then more":      {started("b") + has("b", 3) + started("c") + has("c", 4) + many, true, true},
		"not taken, then more":  {started("b") + has("b", 1) + started("c") + has("c", 4), false, true},
		"not named yet":         {started("b") + many + filed("b"), true, true},
		"others, not named yet": {started("b") + strings.Replace(filed("b"), `"Again"`, `"Other"`, 1), false, true},
		"same words, another":   {started("b") + filed("b") + has("b", 1) + many, false, true},
		"same words, and it":    {started("b") + filed("b") + has("b", 1) + filed("b") + started("c"), true, true},
		"same words, earlier":   {started("a") + filed("a") + started("b") + many, false, true},
		"same words, later":     {started("b") + many + started("c") + filed("c"), false, true},
		"named further on":      {started("b") + filed("b") + many + has("b", 1), false, true},
		"named in a later turn": {started("b") + filed("b") + started("c") + has("c", 4), true, true},
		"another turn alone":    {started("c") + has("c", 4), false, false},
		"the turn is only told": {quotes, false, false},
		"nothing":               {"", false, false},
	} {
		rollout(t, home, thread, c.file)
		if got, err := Took.At(t.Context(), at(home), line.Bytes); (err == nil) != c.tells || got != c.want {
			t.Errorf("%s: %v (%v)", name, got, err)
		}
	}
	elsewhere, _ := SteerLine(id(3), id(9), "b", "Again", nil)
	prompt, _ := PromptLine(id(3), thread, "Again", nil, "", "")
	for name, bad := range map[string]struct {
		home string
		line []byte
	}{"home": {"", line.Bytes}, "file": {home, elsewhere.Bytes}, "line": {home, prompt.Bytes}} {
		if got, err := Took.At(t.Context(), at(bad.home), bad.line); err == nil || got {
			t.Errorf("without a good %s it says %v (%v)", name, got, err)
		}
	}
}
