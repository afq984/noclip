package codex

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript"
)

func asks(method, params string) string {
	return fmt.Sprintf(`{"method":%q,"id":0,"params":{"threadId":%q,"turnId":"t"%s}}`+"\n", method, thread, params)
}

func begins(what, item string) string {
	return fmt.Sprintf(`{"method":"item/%s","params":{"threadId":%q,"turnId":"t","item":%s}}`+"\n", what, thread, item)
}

// askedIn is what the last of the frames asked.
func askedIn(t *testing.T, frames ...string) Asked {
	t.Helper()
	out := decode(t, adapter.Input{Session: thread, Stdout: []byte(strings.Join(frames, ""))})
	last := out.Observations[len(out.Observations)-1]
	var a Asked
	if err := json.Unmarshal(last.Payload, &a); err != nil || last.Kind != "permission" || a.About == nil {
		t.Fatal(last.Kind, string(last.Payload), err)
	}
	return a
}

// What the user is told of a request is all that it asks, whatever it is.
func TestAsked(t *testing.T) {
	for _, c := range []struct {
		method, params, text string
		about                transcript.Asked
	}{
		{"item/tool/requestUserInput", `,"questions":[{"id":"q","header":"Database","question":"Which one?","isSecret":false,"options":[{"label":"Postgres","description":"as in production"},{"label":"SQLite","description":""}]}]`,
			"Which one?\n• Postgres – as in production\n• SQLite", transcript.Asked{What: "question"}},
		{"item/tool/requestUserInput", `,"questions":[{"header":"Name","question":"Who?","options":null},{"header":"Password","question":"And?","isSecret":true}]`,
			"Name\nWho?\n\nPassword\nAnd?", transcript.Asked{What: "question", Several: true, Secret: true}},
		{"mcpServer/elicitation/request", `,"serverName":"srv","mode":"url","message":"Sign in first.","url":"https://example.com/in"`,
			"Sign in first.\nhttps://example.com/in", transcript.Asked{What: "server", From: "srv"}},
		{"item/commandExecution/requestApproval", `,"command":"rm -r build","cwd":"/w","reason":"It's old."`,
			"rm -r build", transcript.Asked{What: "command", Folder: "/w", Reason: "It's old."}},
		{"item/fileChange/requestApproval", `,"reason":"To fix it."`, "To fix it.", transcript.Asked{What: "files"}},
		{"item/permissions/requestApproval", `,"reason":"To fetch it.","permissions":{"network":{"enabled":true},"fileSystem":{"read":["/r"],"write":["/w"]}}`,
			"The network\nTo read /r\nTo write /w\nTo fetch it.", transcript.Asked{What: "access"}},
		{"attestation/generate", `,"reason":5`, "attestation/generate", transcript.Asked{What: "other"}},
	} {
		if a := askedIn(t, asks(c.method, c.params)); a.Method != c.method || a.Text != c.text || *a.About != c.about {
			t.Errorf("%s asks %q, %+v", c.method, a.Text, *a.About)
		}
	}
	if a := askedIn(t, asks("item/fileChange/requestApproval", `,"reason":"`+strings.Repeat("世", maxAsked)+`"`)); len(a.Text) > maxAsked || len(a.Text) < maxAsked-3 {
		t.Error("a long one has", len(a.Text))
	}
	if a := askedIn(t, strings.Replace(asks("item/commandExecution/requestApproval", ""), thread, id(9), 1)); !a.About.Subagent {
		t.Error("a subagent isn't said to have asked")
	}
}

// It stands at the call that asked, or else at the last thing that the file has by then.
func TestAskedAt(t *testing.T) {
	prompt := begins("completed", `{"type":"userMessage","id":"u","clientId":"`+id(1)+`"}`)
	call := begins("started", `{"type":"mcpToolCall","id":"call_1"}`)
	server := asks("mcpServer/elicitation/request", "")
	for _, c := range []struct {
		name, want string
		frames     []string
	}{
		{"nothing", "", []string{server}},
		{"the user's message", id(1), []string{prompt, server}},
		{"a call that runs", "call_1", []string{prompt, call, server}},
		{"a message not filed yet", "call_1", []string{call, begins("started", `{"type":"agentMessage","id":"m1"}`), server}},
		{"a thought not filed yet", "call_1", []string{call, begins("started", `{"type":"reasoning","id":"r1"}`), server}},
		{"a filed message", "m1", []string{call, begins("completed", `{"type":"agentMessage","id":"m1","text":"So."}`), server}},
		{"another thread's", "call_1", []string{call, strings.Replace(begins("started", `{"type":"mcpToolCall","id":"call_2"}`), thread, id(9), 1), server}},
		{"its own call", "call_3", []string{call, asks("item/tool/requestUserInput", `,"itemId":"call_3"`)}},
		{"a subagent's call", "call_1", []string{call, strings.Replace(asks("item/fileChange/requestApproval", `,"itemId":"call_3"`), thread, id(9), 1)}},
	} {
		if a := askedIn(t, c.frames...); a.Item != c.want {
			t.Errorf("%s: it's at %q, want %q", c.name, a.Item, c.want)
		}
	}
}

func filedCall(id, name, output string) (call, result string) {
	return fmt.Sprintf(`{"type":"response_item","payload":{"type":"function_call","id":"f_%s","name":%q,"arguments":"{\"questions\":[{\"question\":\"Which one?\",\"options\":[]}]}","call_id":%q}}`+"\n", id, name, id),
		fmt.Sprintf(`{"type":"response_item","payload":{"type":"function_call_output","id":"o_%s","call_id":%q,"output":%q}}`+"\n", id, id, output)
}

// A question takes the place of its call and of what that got back. Anything else stands
// after what asked it, once, on every page.
func TestViewAsked(t *testing.T) {
	p := newPage(t)
	question, answers := filedCall("call_1", "request_user_input", `{"answers":{}}`)
	ask := func(item, what string) Asked {
		return Asked{Item: item, Text: what, About: &transcript.Asked{What: what}}
	}
	p.file(filedMessage("m1", "Let me ask."), question)
	p.read()
	p.is("Let me ask. | $call_1")
	p.asked = []Asked{ask("call_1", "question")}
	p.read()
	p.is("Let me ask. | !refused")
	if n := p.entries[1].Events[0].Notice; n.Text != "question" || n.Asked.What != "question" {
		t.Errorf("it is %+v", n)
	}
	uid := p.entries[1].Events[0].UID
	if uid == "" {
		t.Error("it has no lasting name")
	}
	other, got := filedCall("call_2", "ask", "declined")
	p.file(answers, other, `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"t","item":{"type":"McpToolCall","id":"call_2"}}}`+"\n", got, filedMessage("m2", "Never mind."),
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t","error":{"message":"No."}}}`+"\n") // it has no name
	p.asked = append(p.asked, ask("call_2", "server"), ask("call_2", "server"), ask("", "other"), ask("gone", "other"), Asked{Item: "m2", Method: "saved before"})
	p.read()
	p.is("Let me ask. | !refused | $call_2!refused!refused |  | =declined | Never mind. | !failed")
	if p.entries[1].Events[0].UID != uid || p.entries[2].Events[1].UID == "" {
		t.Error("its lasting name changed or is missing")
	}

	// A new View has them too, also where it reads a row again.
	p.v = NewView(p.v.home, thread)
	p.v.keep = 1
	p.entries, p.count = nil, 0
	p.read()
	if len(p.entries) != 1 {
		t.Fatal("the View keeps", len(p.entries))
	}
	u, _ := p.v.Since(0)
	rows, _, err := p.v.Older(t.Context(), u.Gen, p.entries[0].ID)
	if err != nil || says(rows) != "Let me ask. | !refused | $call_2!refused!refused |  | =declined | Never mind." {
		t.Fatal("the earlier page is", says(rows), err)
	}
	if e, err := p.v.OlderEntry(t.Context(), u.Gen, rows[1].ID); err != nil || wire(t, e) != wire(t, rows[1]) {
		t.Error("the row alone is", wire(t, e), err)
	}
}
