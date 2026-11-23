package claude

import (
	"flag"
	t "github.com/afq984/noclip/internal/transcript"
	"strings"
	"testing"
)

var _ = flag.Bool("update", false, "reserved for golden regeneration")

func parse(tst *testing.T, s string, sub bool) []t.Event {
	tst.Helper()
	v, e := t.Decode([]byte(s))
	if e != nil {
		tst.Fatal(e)
	}
	return Parse(v, t.Context{Off: 17, Subagent: sub})
}
func TestEnvelopesAndPastes(tst *testing.T) {
	for _, tc := range []struct{ in, want string }{{"\n\n<pasted_content id=\"12\">\na\nb\n</pasted_content id=\"12\">\n", "a\nb"}, {"before\n<pasted_content id=\"ab\">x</pasted_content>\nafter", "before\nx\nafter"}, {"<pasted_content id=\"a\">x</pasted_content id=\"b\">", "<pasted_content id=\"a\">x</pasted_content id=\"b\">"}} {
		if got := UnwrapPastes(tc.in); got != tc.want {
			tst.Fatal(got, tc.want)
		}
	}
	for _, s := range []string{`{"type":"system","subtype":"local_command","content":"unwrapped"}`, `{"type":"user","isMeta":true,"message":{"content":"hidden"}}`, `{"type":"user","isSidechain":true,"message":{"content":"hidden"}}`, `{"type":"attachment","attachment":{"type":"queued_command","content":"agent input","origin":{"kind":"agent"}}}`} {
		if ev := parse(tst, s, false); len(ev) != 0 {
			tst.Fatal(ev)
		}
	}
	events := parse(tst, `{"type":"user","isSidechain":true,"message":{"content":"child"}}`, true)
	if len(events) != 1 || events[0].ID.Off != 17 {
		tst.Fatal(events)
	}
}

func TestUserOrigins(tst *testing.T) {
	for _, tc := range []struct {
		name, row, kind, label, text string
	}{
		{"human", `{"type":"user","origin":{"kind":"human"},"message":{"content":"start"}}`, "user", "prompt", "start"},
		{"legacy", `{"type":"user","message":{"content":"start"}}`, "user", "prompt", "start"},
		{"image companion", `{"type":"user","origin":{"kind":"human"},"isMeta":true,"message":{"content":[{"type":"text","text":"image companion"}]}}`, "", "", ""},
		{"system meta", `{"type":"user","isMeta":true,"promptSource":"system","message":{"content":"system detail"}}`, "user", "system", "system detail"},
		{"task blocks", `{"type":"user","origin":{"kind":"task-notification","producer":"session-task","runId":"run-test"},"promptId":"p-test","promptSource":"system","turnOrigin":"test","turnPosition":1,"queueSkipAttachments":true,"message":{"content":[{"type":"text","text":"<task-notification><summary>Fixture finished.</summary></task-notification>"}]}}`, "notice", "task-notification", "Fixture finished."},
		{"task string", `{"type":"user","origin":{"kind":"task-notification"},"message":{"content":"<task-notification><tool-use-id>call</tool-use-id><result>Fixture output.</result></task-notification>"}}`, "notice", "task-notification", "Fixture output."},
		{"other origin", `{"type":"user","origin":{"kind":"scheduled"},"message":{"content":[{"type":"text","text":"Fixture update."}]}}`, "notice", "non-human-origin", "Fixture update."},
		{"null origin", `{"type":"user","origin":null,"message":{"content":"Fixture update."}}`, "notice", "non-human-origin", "Fixture update."},
	} {
		tst.Run(tc.name, func(tst *testing.T) {
			events := parse(tst, tc.row, false)
			if tc.kind == "" && len(events) == 0 {
				return
			}
			if len(events) != 1 || events[0].Kind != t.Kind(tc.kind) {
				tst.Fatalf("want %q, got %+v", tc.kind, events)
			}
			ev := events[0]
			if ev.User != nil && (ev.User.Source != tc.label || ev.User.Text != tc.text) ||
				ev.Notice != nil && (ev.Notice.Code != tc.label || ev.Notice.Text != tc.text) {
				tst.Fatalf("unexpected event body: user=%+v notice=%+v", ev.User, ev.Notice)
			}
		})
	}
}

func TestResultFactsAndOrder(tst *testing.T) {
	events := parse(tst, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c","is_error":true,"content":[{"type":"text","text":"user rejected"},{"type":"tool_reference","tool_name":"Read"},{"type":"image","source":{"media_type":"image/png","data":"YWJjZA=="}}]}]},"toolUseResult":{"agentId":"a123abc","answers":{"z":"raw, answer","a":"other"},"returnCode":2,"structuredPatch":[],"filePath":"new"}}`, false)
	r := events[0].Result
	if r.Status != "denied" || r.Exit == nil || *r.Exit != 2 || r.AgentID != "a123abc" || !r.Created || r.Text != "user rejected" || r.Lines != 1 || r.Answers[0].Question != "z" || r.Answers[0].Answer != "raw, answer" || r.Images[0].Bytes != 4 {
		tst.Fatal(r)
	}
	async := parse(tst, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c","is_error":true,"content":"not an error"}]},"toolUseResult":{"isAsync":true}}`, false)[0].Result
	if async.Status != "running" || async.Text != "" {
		tst.Fatal(async)
	}
	task := userText("<task-notification><task-id>not-an-agent</task-id><tool-use-id>c</tool-use-id><status>FAILED</status><summary>summary</summary><result>report</result></task-notification>", "prompt", false)[0].Task
	if task.AgentID != "" || task.Status != "failed" || task.Text != "report" {
		tst.Fatal(task)
	}
}
func TestClassifierFields(tst *testing.T) {
	for _, tc := range []struct{ name, input, kind string }{{"Bash", `{"command":"echo hi"}`, "exec"}, {"Edit", `{"file_path":"f","old_string":"a","new_string":"b","replace_all":true}`, "edit"}, {"MultiEdit", `{"file_path":"f"}`, "edit"}, {"Read", `{"file_path":"f","offset":1,"limit":2}`, "read"}, {"Grep", `{"pattern":"needle","path":"src"}`, "search"}, {"WebSearch", `{"query":"q"}`, "search"}, {"WebFetch", `{"url":"https://example.test"}`, "fetch"}, {"move", `{"from":"a","to":"b"}`, "move"}, {"delete", `{"path":"a"}`, "delete"}, {"Agent", `{"model":"sonnet","description":"desc","prompt":"whole prompt"}`, "task"}, {"TodoWrite", `{"todos":[{"content":"work","status":"completed"}]}`, "plan"}, {"anything", `{"question":"pick","options":["a","b"]}`, "question"}, {"unknown", `{"value":"first"}`, "other"}} {
		v, e := t.Decode([]byte(tc.input))
		if e != nil {
			tst.Fatal(e)
		}
		c := t.Tool("c", tc.name, v)
		if c.Tool != tc.kind || len([]rune(c.Title)) > 200 {
			tst.Fatal(c)
		}
		switch tc.name {
		case "Grep":
			if c.Title != "needle" || c.Where != "src" {
				tst.Fatal(c)
			}
		case "Edit":
			if !c.ReplaceAll || c.Diff.Files[0].Added != 1 || c.Diff.Files[0].Removed != 1 {
				tst.Fatal(c)
			}
		case "MultiEdit":
			if c.Diff != nil {
				tst.Fatal(c)
			}
		case "Read":
			if c.Range == nil || *c.Range != [2]int{1, 3} {
				tst.Fatal(c)
			}
		case "WebSearch":
			if c.Where != "web" {
				tst.Fatal(c)
			}
		case "Agent":
			if c.Agent.Type != "sonnet" || c.Agent.Prompt.Text != "whole prompt" {
				tst.Fatal(c)
			}
		case "TodoWrite":
			if c.Plan[0].Status != "done" {
				tst.Fatal(c)
			}
		}
	}
}
func TestQuestionAndPlanGuards(tst *testing.T) {
	qs := strings.Repeat(`{"question":"q","options":["a"]},`, 12)
	v, e := t.Decode([]byte(`{"questions":[` + strings.TrimSuffix(qs, ",") + `]}`))
	if e != nil {
		tst.Fatal(e)
	}
	if c := t.Tool("c", "AskUserQuestion", v); len(c.Questions) != 9 {
		tst.Fatal(c)
	}
	var entries []string
	for i := 0; i < 205; i++ {
		entries = append(entries, `{"step":"x","status":"new-status"}`)
	}
	v, _ = t.Decode([]byte(`{"plan":[` + strings.Join(entries, ",") + `]}`))
	c := t.Tool("c", "update_plan", v)
	if len(c.Plan) != 200 || c.Plan[0].Status != "pending" {
		tst.Fatal(c)
	}
}

func TestChannelNoticeRows(tst *testing.T) {
	for _, row := range []string{
		`{"type":"user","message":{"content":"[noclip] 1 new message from planner. Read them with: /agent bin/noclip msg inbox"}}`,
		`{"type":"user","message":{"content":[{"type":"text","text":"[hub] 2 new messages from planner. Read them with: /bin/noclip msg inbox"}]}}`,
	} {
		if got := parse(tst, row, false); len(got) != 1 || got[0].Notice == nil || got[0].Notice.Code != "channel" {
			tst.Fatal(got)
		}
	}
	for _, row := range []string{
		`{"type":"attachment","attachment":{"type":"hook_additional_context","content":["[noclip] 1 new message from planner. Read them with: /bin/noclip msg inbox"]}}`,
		`{"type":"user","isMeta":true,"message":{"content":"[noclip] 1 new message from planner. Read them with: /bin/noclip msg inbox"}}`,
	} {
		if got := parse(tst, row, false); len(got) != 0 {
			tst.Fatal(got)
		}
	}
}
