package codex

import (
	"flag"
	t "github.com/afq984/noclip/internal/transcript"
	"testing"
)

var _ = flag.Bool("update", false, "reserved for golden regeneration")

func TestOutput(tst *testing.T) {
	for _, tc := range []struct {
		input, output string
		exit          int
	}{{`{"output":"ok","metadata":{"exit_code":3}}`, "ok", 3}, {"plain", "plain", 0}, {`{"other":1}`, `{"other":1}`, 0}} {
		got, code := Output(&t.Value{Scalar: tc.input})
		if got != tc.output || (tc.exit != 0 && (code == nil || *code != tc.exit)) {
			tst.Fatal(got, code)
		}
	}
}
func TestUnified(tst *testing.T) {
	got := Unified("@@ -1 +2,2 @@\n-old\n+new\n same\n\\ No newline at end of file\n@@ -4,0 +5 @@\n+added\n")
	if len(got) != 2 || got[0].Old != [2]int{1, 1} || got[0].New != [2]int{2, 2} || len(got[0].Lines) != 3 {
		tst.Fatal(got)
	}
}
func TestCodeModeFacts(tst *testing.T) {
	v, e := t.Decode([]byte(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"item","command":["bash","-lc","cat file"],"parsed_cmd":[{"type":"read","path":"file"}],"exit_code":0,"status":"completed","aggregated_output":"text"}}}`))
	if e != nil {
		tst.Fatal(e)
	}
	events := Parse(v, t.Context{Off: 42})
	if len(events) != 2 || events[0].Call.Tool != "read" || events[0].Call.Path != "file" || events[1].Result.CallID != "item" || events[1].ID.N != 1 || events[1].Result.Status != "ok" {
		tst.Fatal(events)
	}
}

func TestActivityUnknownsStayVisible(tst *testing.T) {
	for _, row := range []string{
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"Extension","kind":"future-extension"}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"Extension","kind":"web.search","action":{"type":"future-action"}}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"SubAgentActivity","kind":"started"}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"SubAgentActivity","kind":"future-state","agent_thread_id":"child"}}}`,
		`{"type":"response_item","payload":{"type":"future-item"}}`,
	} {
		v, e := t.Decode([]byte(row))
		if e != nil {
			tst.Fatal(e)
		}
		events := Parse(v, t.Context{})
		if len(events) != 1 || events[0].Unknown == nil {
			tst.Fatal("unknown activity was swallowed")
		}
	}
}
func TestSubagentPairingWithoutHistory(tst *testing.T) {
	started, _ := t.Decode([]byte(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"SubAgentActivity","id":"item-1","kind":"started","agent_thread_id":"child"}}}`))
	completed, _ := t.Decode([]byte(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"SubAgentActivity","id":"item-2","kind":"completed","agent_thread_id":"child"}}}`))
	call := Parse(started, t.Context{Off: 10})[0].Call
	task := Parse(completed, t.Context{Off: 20})[0].Task
	if call.CallID != task.CallID || task.AgentID != "child" || task.Status != "completed" {
		tst.Fatal("lifecycle pairing failed")
	}
}
func TestEncryptedAgentContentNeverDisplayed(tst *testing.T) {
	v, _ := t.Decode([]byte(`{"type":"response_item","payload":{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"synthetic-hidden"}]}}`))
	if len(Parse(v, t.Context{})) != 0 {
		tst.Fatal("encrypted transport context displayed")
	}
}
