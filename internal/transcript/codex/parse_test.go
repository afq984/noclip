package codex

import (
	"encoding/json"
	"flag"
	"fmt"
	t "github.com/afq984/noclip/internal/transcript"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

// The name stays Codex's own, as what compares it goes by that.
func TestCallsAreSaidInWords(tst *testing.T) {
	call := func(kind, name, more string) string {
		return `{"type":"response_item","payload":{"type":"` + kind + `","name":"` + name + `","call_id":"c"` + more + `}}`
	}
	item := func(rest string) string {
		return `{"type":"event_msg","payload":{"type":"item_completed","item":{` + rest + `}}}`
	}
	for row, want := range map[string]string{
		call("function_call", "exec_command", `,"arguments":"{\"cmd\":\"ls\"}"`):                                      "exec_command Command",
		call("function_call", "write_stdin", `,"arguments":"{}"`):                                                     "write_stdin Input to command",
		call("function_call", "view_image", `,"arguments":"{}"`):                                                      "view_image Image",
		call("function_call", "update_plan", `,"arguments":"{\"plan\":[]}"`):                                          "update_plan To do",
		call("function_call", "wait", `,"arguments":"{\"cell_id\":\"1\"}"`):                                           "wait Wait",
		call("function_call", "sleep", `,"namespace":"clock","arguments":"{\"duration_ms\":5}"`):                      "sleep Wait",
		call("function_call", "spawn_agent", `,"namespace":"collaboration","arguments":"{}"`):                         "spawn_agent Agent",
		call("function_call", "send_message", `,"namespace":"collaboration","arguments":"{}"`):                        "send_message Message to agent",
		call("function_call", "send_message", `,"namespace":"mcp__mail","arguments":"{}"`):                            "send_message ",
		call("function_call", "new_tool", `,"arguments":"{}"`):                                                        "new_tool ",
		call("custom_tool_call", "exec", `,"input":"text(1)"`):                                                        "exec Script",
		call("custom_tool_call", "apply_patch", `,"input":"*** Begin Patch"`):                                         "apply_patch Edit",
		item(`"type":"CommandExecution","id":"c","command":["bash","-lc","ls"],"parsed_cmd":[{"type":"list_files"}]`): "exec_command Command",
		item(`"type":"CommandExecution","id":"c","command":["bash","-lc","cat a"],"parsed_cmd":[{"type":"read"}]`):    "exec_command Command",
		item(`"type":"CommandExecution","id":"c","command":["cat","a"],"parsed_cmd":[{"type":"read","path":"a"}]`):    "exec_command Read",
		item(`"type":"FileChange","id":"c","changes":{"/a":{"type":"delete"}}`):                                       "apply_patch Edit",
		item(`"type":"WebSearch","id":"c","action":{"type":"search","query":"weather"}`):                              "web.search Web search",
		item(`"type":"WebSearch","id":"c","action":{"type":"open_page","url":"https://a.b"}`):                         "web.search Web page",
		item(`"type":"WebSearch","id":"c","action":{"type":"find_in_page","url":"https://a.b","pattern":"x"}`):        "web.search Find in page",
		item(`"type":"SubAgentActivity","id":"c","kind":"started","agent_thread_id":"t","agent_path":"/root/review"`): "subagent Agent",
	} {
		v, err := t.Decode([]byte(row))
		if err != nil {
			tst.Fatal(row, err)
		}
		got := ""
		if events := Parse(v, t.Context{}); len(events) > 0 && events[0].Call != nil {
			got = events[0].Call.Name + " " + events[0].Call.Label
		}
		if got != want {
			tst.Errorf("%s is %q, want %q", row, got, want)
		}
	}
}

// What a row says again that has rows of its own isn't shown twice, or as unknown. The rows
// are Codex 0.180.0's.
func TestActivityOnce(tst *testing.T) {
	item := func(rest string) string {
		return `{"type":"event_msg","payload":{"type":"item_completed","item":{` + rest + `}}}`
	}
	for row, want := range map[string]string{
		item(`"type":"McpToolCall","id":"call_1","server":"srv","tool":"ask"`):                                                  "",
		item(`"type":"Extension","kind":"clock.sleep","id":"call_3","durationMs":5`):                                            "",
		item(`"type":"ImageView","id":"call_2","path":"file:///w/dot.png"`):                                                     "",
		`{"type":"response_item","payload":{"type":"web_search_call","id":"ws1","action":{"type":"search","query":"weather"}}}`: "",
		item(`"type":"WebSearch","id":"ws1","query":"weather","action":{"type":"search","query":"weather"}`):                    "search ws1 weather",
		item(`"type":"WebSearch","id":"ws2","query":"","action":{"type":"open_page","url":"https://example.com/a"}`):            "fetch ws2 https://example.com/a",
		item(`"type":"WebSearch","id":"ws3","query":"","action":{"type":"find_in_page","url":"https://a.b","pattern":"word"}`):  "search ws3 word",
		item(`"type":"AgentMessage","id":"m1","content":[{"type":"Text","text":"All done."}]`):                                  "",
		item(`"type":"AgentMessage","id":"c2","content":[{"type":"Text","text":"Halfway."}],"delivery":"async"`):                "to the user: Halfway.",
		item(`"type":"ContextCompaction","id":"c1"`):                                                                            "",
		`{"type":"compacted","payload":{"message":"A summary."}}`:                                                               "compaction",
	} {
		v, err := t.Decode([]byte(row))
		if err != nil {
			tst.Fatal(err)
		}
		got := ""
		for i, e := range Parse(v, t.Context{}) {
			switch {
			case i == 0 && e.Call != nil:
				got = e.Call.Tool + " " + e.Call.CallID + " " + e.Call.Title
			case i == 0 && e.Boundary != nil:
				got = e.Boundary.Type
			case i == 0 && e.Text != nil && e.Text.ToUser:
				got = "to the user: " + e.Text.Text
			case i != 1 || e.Result == nil:
				tst.Error(row, "has", e)
			}
		}
		if got != want {
			tst.Errorf("%s is %q, want %q", row, got, want)
		}
	}
}

// A review and a compact as Codex 0.180.0 and 0.177.3 file them. The user sees the command that
// began a review, and its text once.
func TestCommandRows(tst *testing.T) {
	entered := func(target string) string {
		return `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"t","item":{"type":"EnteredReviewMode","id":"e",` + target + `}}}`
	}
	said := func(role, text, kind, more string) string {
		return `{"type":"response_item","payload":{"type":"message","role":"` + role + `","content":[{"type":"` + map[string]string{"user": "input", "assistant": "output"}[role] + `_text","text":"` + text +
			`"}],"internal_chat_message_metadata_passthrough":{"turn_id":"t","content_item_kinds":["` + kind + `"]}},"metadata":{"client_authored":false` + more + `}}`
	}
	const told = `<user_action>\n  <context>User initiated a review task`
	for row, want := range map[string]string{
		entered(`"target":{"type":"uncommittedChanges"},"user_facing_hint":"current changes"`):                             "command /review",
		entered(`"target":{"type":"custom","instructions":"look at f only"},"user_facing_hint":"look at f only"`):          "command /review look at f only",
		entered(`"target":{"type":"baseBranch","branch":"main"},"user_facing_hint":"changes against 'main'"`):              "command /review changes against 'main'",
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"ExitedReviewMode","review_output":null}}}`: "",
		said("user", told+`. Here's the full review output`, "unknown", ""):                                                "",
		said("user", told+`, but was interrupted.</context>`, "unknown", ""):                                               "",
		said("user", told+`. Why?`, "user.text", ""):                                                                       "prompt <user_action>\n  <context>User initiated a review task. Why?",
		strings.Replace(said("user", told+`?`, "unknown", ""), `"client_authored":false`, `"client_authored":true`, 1):     "prompt <user_action>\n  <context>User initiated a review task?",
		said("user", `What does <user_action> mean?`, "user.text", ""):                                                     "prompt What does <user_action> mean?",
		said("assistant", "A summary", "unknown", `,"compaction_output":true`):                                             "",
		said("assistant", "An answer", "unknown", `,"compaction_output":false`):                                            "An answer",
	} {
		v, err := t.Decode([]byte(row))
		if err != nil {
			tst.Fatal(err)
		}
		got := ""
		for _, e := range Parse(v, t.Context{}) {
			switch {
			case e.User != nil:
				got += e.User.Source + " " + e.User.Text
			case e.Text != nil:
				got += e.Text.Text
			default:
				got += string(e.Kind)
			}
		}
		if got != want {
			tst.Errorf("%s is %q, want %q", row, got, want)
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

func TestHookPromptClassification(tst *testing.T) {
	for _, tc := range []struct {
		row, kind, code string
	}{
		{`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<hook_prompt hook_run_id=\"run\">\n[noclip] 1 new message from builder. Read it with: /agent bin/noclip msg inbox\n</hook_prompt>"}]}}`, "notice", "channel"},
		{`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<hook_prompt hook_run_id=\"run\">Other hook output.</hook_prompt>"}],"internal_chat_message_metadata_passthrough":{"content_item_metadata":[{"provenance":{"type":"harness","hook":true}}]}}}`, "notice", "hook-prompt"},
		{`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"[hub] 1 new message from builder. Read it with: /bin/noclip msg inbox"}]}}`, "notice", "channel"},
		{`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"[hub] 1 new message from builder. Read it with: /agent bin/noclip msg inbox"},{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}}`, "user", ""},
		{`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<hook_prompt>literal input</hook_prompt>"}]}}`, "user", ""},
		{`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"HookPrompt"}}}`, "", ""},
		{`{"type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"Hook context"}]}}`, "", ""},
	} {
		value, err := t.Decode([]byte(tc.row))
		if err != nil {
			tst.Fatal(err)
		}
		got := Parse(value, t.Context{})
		if tc.kind == "" {
			if len(got) != 0 {
				tst.Fatal(tc.row, got)
			}
		} else if len(got) != 1 || string(got[0].Kind) != tc.kind || tc.code != "" && (got[0].Notice == nil || got[0].Notice.Code != tc.code) {
			tst.Fatal(tc.row, got)
		}
	}
}

func TestUsesDaemonReadsPaneHomeAndBothPIDFiles(tst *testing.T) {
	base := tst.TempDir()
	proc := filepath.Join(base, "proc")
	codexHome := filepath.Join(base, "custom-codex")
	state := filepath.Join(codexHome, "app-server-daemon")
	for _, dir := range []string{state, filepath.Join(proc, "101", "fd"), filepath.Join(proc, "102", "fd")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			tst.Fatal(err)
		}
	}
	tst.Setenv("CODEX_HOME", filepath.Join(base, "different"))
	if err := os.WriteFile(filepath.Join(proc, "101", "environ"), []byte("CODEX_HOME="+codexHome+"\x00"), 0600); err != nil {
		tst.Fatal(err)
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		tst.Fatal(err)
	}
	for i, fd := range fds {
		defer syscall.Close(fd)
		inode, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
		if err != nil {
			tst.Fatal(err)
		}
		if err := os.Symlink(inode, filepath.Join(proc, fmt.Sprint(101+i), "fd", "3")); err != nil {
			tst.Fatal(err)
		}
	}
	for _, name := range []string{"daemon.pid", "app-server.pid"} {
		path := filepath.Join(state, name)
		if err := os.WriteFile(path, []byte(`{"pid":102}`), 0600); err != nil {
			tst.Fatal(err)
		}
		if uses, err := UsesDaemon(tst.Context(), base, proc, 101); err != nil || !uses {
			tst.Fatal(name, uses, err)
		}
		if err := os.Remove(path); err != nil {
			tst.Fatal(err)
		}
	}
}

func TestInterruptedTurn(tst *testing.T) {
	for _, tc := range []struct{ row, want string }{
		{`{"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`, "interrupted"},
		{`{"type":"event_msg","payload":{"type":"turn_aborted","reason":"replaced"}}`, ""},
		{`{"type":"event_msg","payload":{"type":"task_complete","error":{"message":"No."}}}`, "failed"},
		{`{"type":"event_msg","payload":{"type":"task_complete","error":null}}`, ""},
		{`{"type":"event_msg","payload":{"type":"task_complete"}}`, ""},
		{`{"type":"response_item","payload":{"type":"configuration_update","reasoning":{"effort":"low"}}}`, ""},
		{`{"type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"<turn_aborted>context</turn_aborted>"}]}}`, ""},
		{`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<turn_aborted>context</turn_aborted>"}]}}`, "prompt"},
	} {
		v, err := t.Decode([]byte(tc.row))
		if err != nil {
			tst.Fatal(err)
		}
		events := Parse(v, t.Context{Off: 42})
		got := ""
		if len(events) == 1 && events[0].ID.Off == 42 {
			switch e := events[0]; {
			case e.Notice != nil:
				got = e.Notice.Code
			case e.User != nil:
				got = e.User.Source
			default:
				tst.Fatal(tc.row, events)
			}
		} else if len(events) != 0 {
			tst.Fatal(tc.row, events)
		}
		if got != tc.want {
			tst.Errorf("%s: got %q, want %q", tc.row, got, tc.want)
		}
	}
}

// Codex says some things to the model under the user's name. They aren't the user's.
func TestWhatCodexSaysAsTheUser(tst *testing.T) {
	for _, tc := range []struct{ kinds, texts, want string }{
		{`["agents_md.instructions","environments.environment_context"]`, `["# AGENTS.md instructions for /work","<environment_context>"]`, ""},
		{`["generic.turn_aborted"]`, `["<turn_aborted>The user interrupted the previous turn on purpose.</turn_aborted>"]`, ""},
		{`["skills.selected_skill_instructions"]`, `["<skill><name>tidy</name></skill>"]`, ""},
		{`["user.text","images.wrapper","user.image","images.wrapper"]`, `["Look.","<image name=[Image #1] path=/a.png>","","</image>"]`, "user: Look.\n"},
		{`["environments.environment_context","user.text"]`, `["<environment_context>","Both"]`, "user: Both"},
		{`["user.text"]`, `["<turn_aborted>is what I typed</turn_aborted>"]`, "user: <turn_aborted>is what I typed</turn_aborted>"},
		{`["shell.user_command"]`, `["<user_shell_command>ls</user_shell_command>"]`, "user: <user_shell_command>ls</user_shell_command>"},
		{`["unknown"]`, `["Who knows"]`, "user: Who knows"},
		{`[]`, `["# AGENTS.md instructions for /work"]`, "user: # AGENTS.md instructions for /work"},
		{`["generic.turn_aborted"]`, `["Of one kind,","two pieces"]`, ""},
		{`["images.wrapper","user.text"]`, `["Of two kinds,","three","pieces"]`, "user: Of two kinds,\nthree\npieces"},
		{subagentKind, `["<subagent_notification>\n{\"agent_path\":\"x\",\"status\":{\"completed\":\"All good.\"}}\n</subagent_notification>"]`, "task-notification: All good."},
		{subagentKind, `["<subagent_notification>{\"status\":{\"completed\":null}}</subagent_notification>"]`, "task-notification: completed"},
		{subagentKind, `["<subagent_notification>{\"status\":\"shutdown\"}</subagent_notification>"]`, "task-notification: shutdown"},
		{subagentKind, `["<subagent_notification>{"]`, "task-notification: <subagent_notification>{"},
	} {
		var texts []string
		if err := json.Unmarshal([]byte(tc.texts), &texts); err != nil {
			tst.Fatal(err)
		}
		var content []map[string]string
		for _, text := range texts {
			content = append(content, map[string]string{"type": "input_text", "text": text})
		}
		row, _ := json.Marshal(content)
		v, err := t.Decode([]byte(`{"type":"response_item","payload":{"type":"message","role":"user","content":` + string(row) +
			`,"internal_chat_message_metadata_passthrough":{"content_item_kinds":` + tc.kinds + `}}}`))
		if err != nil {
			tst.Fatal(err)
		}
		got := ""
		for _, e := range Parse(v, t.Context{}) {
			switch {
			case e.User != nil:
				got += "user: " + e.User.Text
			case e.Notice != nil:
				got += e.Notice.Code + ": " + e.Notice.Text
			default:
				got += string(e.Kind)
			}
		}
		if got != tc.want {
			tst.Errorf("%s %s: got %q, want %q", tc.kinds, tc.texts, got, tc.want)
		}
	}
}

const subagentKind = `["multi_agent.subagent_notification"]`
