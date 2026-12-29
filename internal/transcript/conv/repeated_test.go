package conv

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/transcript"
)

// A command that a Codex model calls directly is three rows of the file, and one
// step here, whichever way it's paged. One that never ran has only the call and
// the output, and one that still runs only the call.
func TestCodexCommandsAreShownOnce(t *testing.T) {
	call := func(turn, id string) string {
		return fmt.Sprintf(`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"%s","arguments":"{\"cmd\":\"make %[1]s\"}","internal_chat_message_metadata_passthrough":{"turn_id":"%[2]s"}}}`, id, turn)
	}
	output := func(turn, id, text string) string {
		return fmt.Sprintf(`{"type":"response_item","payload":{"type":"function_call_output","call_id":"%s","output":"%s","internal_chat_message_metadata_passthrough":{"turn_id":"%s"}}}`, id, text, turn)
	}
	item := func(turn, id string) string {
		return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"%s","item":{"type":"CommandExecution","id":"%s","command":["/usr/bin/bash","-lc","make %[2]s"],"status":"failed","exit_code":2,"aggregated_output":"no rule"}}}`, turn, id)
	}
	message := func(text string) string {
		return fmt.Sprintf(`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"%s"}]}}`, text)
	}
	end := `{"type":"event_msg","payload":{"type":"task_complete"}}`
	rows := []string{
		call("a", "plain"), item("a", "plain"), output("a", "plain", "wrapped"),
		call("a", "background"), output("a", "background", "still runs"), message("Meanwhile."), item("a", "background"),
		call("a", "refused"), output("a", "refused", "rejected by user"), end,
		call("b", "again"), end, item("c", "again"), // another turn's
		call("d", "running"),
	}
	home, id := t.TempDir(), "01a15321-8cfa-7c43-84fe-16ae450c8b4e"
	put(t, filepath.Join(home, ".codex/sessions/2026/12/02/rollout-2026-12-02T10-00-00-"+id+".jsonl"), strings.Join(rows, "\n")+"\n")
	r := Resolver{Home: home}
	s := r.Service(r.ByKey("codex/" + id))
	want := []string{
		"call plain", "result plain error no rule",
		"text", "call background", "result background error no rule",
		"call refused", "result refused denied rejected by user",
		"call again", "call again", "result again error no rule",
		"call running",
	}
	expect := func(way string, events []transcript.Event) {
		t.Helper()
		var got []string
		for _, e := range events {
			switch {
			case e.Call != nil:
				got = append(got, "call "+e.Call.CallID)
			case e.Result != nil:
				got = append(got, fmt.Sprintf("result %s %s %s", e.Result.CallID, e.Result.Status, e.Result.Text))
			default:
				got = append(got, string(e.Kind))
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s:\n%q\nnot\n%q", way, got, want)
		}
	}
	page, err := s.Tail(Budget{})
	if err != nil || !page.FromStart {
		t.Fatal(err, page)
	}
	expect("the whole", page.Events)
	// Each row by itself: what stands for it may be on another page.
	var up, down []transcript.Event
	for at := (transcript.Pos{KeyH: page.Cursor.KeyH, Gen: page.Cursor.Gen, Off: page.Cursor.Off}); at.Off > 0; {
		p, err := s.Before(at, Budget{Bytes: 1})
		if err != nil {
			t.Fatal(err)
		}
		up, at = append(slices.Clone(p.Events), up...), p.Start
	}
	expect("upwards", up)
	at := page.Cursor
	at.Off, at.Anchor = 0, 0
	for more := true; more; {
		p, err := s.Since(at, Budget{Bytes: 1})
		if err != nil || p.Reset != nil {
			t.Fatal(err, p.Reset)
		}
		down, at, more = append(down, p.Events...), p.Cursor, p.More
	}
	expect("downwards", down)
}
