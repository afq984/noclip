package claude

import (
	"encoding/json"
	"flag"
	"fmt"
	t "github.com/afq984/noclip/internal/transcript"
	"math/rand/v2"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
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

// The pinned CLI writes a failed command's output as the second row here. Only
// such a row is output: a user row with the same text is a prompt.
func TestCommandOutput(tst *testing.T) {
	for _, tc := range []struct{ name, row, kind, text string }{
		{"output", `{"type":"system","subtype":"local_command","content":"<local-command-stdout>Total cost: $0</local-command-stdout>"}`, "notice", "Total cost: $0"},
		{"failure", `{"type":"system","subtype":"local_command","content":"<local-command-stderr>Error during compaction: API Error: 400</local-command-stderr>","commandOutcome":{"kind":"failed"}}`, "notice", "Error during compaction: API Error: 400"},
		{"coloured failure", `{"type":"system","subtype":"local_command","content":"\u001b[31m<local-command-stderr>\u001b[1mbad\u001b[0m\nline</local-command-stderr>"}`, "notice", "bad\nline"},
		{"empty failure", `{"type":"system","subtype":"local_command","content":"<local-command-stderr> </local-command-stderr>"}`, "", ""},
		{"meta failure", `{"type":"system","subtype":"local_command","isMeta":true,"content":"<local-command-stderr>bad</local-command-stderr>"}`, "", ""},
		{"another subtype", `{"type":"system","subtype":"informational","content":"<local-command-stderr>bad</local-command-stderr>"}`, "", ""},
		{"prompt", `{"type":"user","message":{"content":"<local-command-stderr>bad</local-command-stderr>"}}`, "user", "<local-command-stderr>bad</local-command-stderr>"},
		{"prompt blocks", `{"type":"user","message":{"content":[{"type":"text","text":"<local-command-stderr>bad</local-command-stderr>"}]}}`, "user", "<local-command-stderr>bad</local-command-stderr>"},
	} {
		tst.Run(tc.name, func(tst *testing.T) {
			var kind, text string
			for _, e := range parse(tst, tc.row, false) {
				if kind += string(e.Kind); e.Notice != nil && e.Notice.Code == "command-output" {
					text += e.Notice.Text
				} else if e.User != nil && e.User.Source == "prompt" {
					text += e.User.Text
				}
			}
			if kind != tc.kind || text != tc.text {
				tst.Errorf("%q %q, want %q %q", kind, text, tc.kind, tc.text)
			}
		})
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
		{"task string", `{"type":"user","origin":{"kind":"task-notification"},"message":{"content":"<task-notification><tool-use-id>call</tool-use-id><result>Fixture output.</result></task-notification>"}}`, "task", "", ""},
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

// What the user answered to a card. The rows are as 2.1.332 and 2.1.355 write them.
func TestAnswers(tst *testing.T) {
	const color = `{"question":"Which color?","header":"Color","multiSelect":false,"options":[{"label":"Red"},{"label":"Blue"}]}`
	const parts = `{"question":"Which parts?","header":"Parts","multiSelect":true,"options":[{"label":"Head"},{"label":"Body, whole"}]}`
	for name, c := range map[string]struct {
		result string
		want   [][2]string // question and answer
	}{
		"one picked":                  {`{"questions":[` + color + `],"answers":{"Which color?":"Blue"}}`, [][2]string{{"Which color?", "Blue"}}},
		"several picked":              {`{"questions":[` + parts + `],"answers":{"Which parts?":"Head, Body, whole"}}`, [][2]string{{"Which parts?", "Head, Body, whole"}}},
		"own words":                   {`{"questions":[` + color + `],"answers":{"Which color?":"Green,\nlike \"this\""},"annotations":{}}`, [][2]string{{"Which color?", "Green,\nlike \"this\""}}},
		"two questions":               {`{"questions":[` + color + `,` + parts + `],"answers":{"Which color?":"Red","Which parts?":"Head"}}`, [][2]string{{"Which color?", "Red"}, {"Which parts?", "Head"}}},
		"a reply to the card":         {`{"questions":[` + color + `],"answers":{},"response":"Neither.\nAsk me later."}`, [][2]string{{"Which color?", "Neither.\nAsk me later."}}},
		"a reply to two questions":    {`{"questions":[` + color + `,` + parts + `],"answers":{},"response":"Neither."}`, [][2]string{{"", "Neither."}}},
		"turned down":                 {`"Error: not now"`, nil},
		"another tool's \"response\"": {`{"response":"200 OK"}`, nil},
	} {
		for _, key := range []string{"toolUseResult", "tool_use_result"} { // in the file, and as it's printed
			r := parse(tst, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c","content":"x"}]},"`+key+`":`+c.result+`}`, false)[0].Result
			if !slices.EqualFunc(r.Answers, c.want, func(got t.QA, want [2]string) bool { return got == t.QA{Question: want[0], Answer: want[1]} }) {
				tst.Errorf("%s, %s: %+v", name, key, r.Answers)
			}
		}
	}
}

// A plan is shown whole, with what became of it. The rows are as 2.1.332 writes
// them, and tool_use_result is what it prints.
func TestPlan(tst *testing.T) {
	const denied = "The user doesn't want to proceed with this tool use. STOP what you are doing."
	call := parse(tst, `{"type":"assistant","message":{"content":[{"id":"c","input":{"plan":"\n## The *plan*\n\n- One\n","planFilePath":"/p.md"},"name":"ExitPlanMode","type":"tool_use"}]}}`, false)[0].Call
	if call.Tool != "proposal" || call.Title != "The *plan*" || call.Proposal == nil || call.Proposal.Text != "\n## The *plan*\n\n- One\n" || len(call.Proposal.Sum) != 16 {
		tst.Fatalf("%+v", call)
	}
	if none := parse(tst, `{"type":"assistant","message":{"content":[{"id":"c","input":{},"name":"ExitPlanMode","type":"tool_use"}]}}`, false)[0].Call; none.Tool != "proposal" || none.Proposal != nil {
		tst.Errorf("without a text: %+v", none)
	}
	for name, c := range map[string]struct{ result, extra, want string }{
		"approved":                            {`"content":"User has approved your plan. You can now start.\n\n## Approved Plan:\n## The *plan*"`, `"toolUseResult":{"plan":"## The *plan*\n\n- One","isAgent":false}`, "ok approved same"},
		"as it's printed":                     {`"content":"User has approved your plan."`, `"tool_use_result":{"plan":"## The *plan*\n\n- One","isAgent":false}`, "ok approved same"},
		"another one approved":                {`"content":"User has approved your plan."`, `"toolUseResult":{"plan":"## Another"}`, "ok approved other"},
		"without a plan":                      {`"content":"User has approved exiting plan mode."`, `"toolUseResult":{"plan":null}`, "ok User has approved exiting plan mode."},
		"sent back":                           {`"is_error":true,"content":"` + strings.ReplaceAll(PlanSaid, "\n", `\n`) + `Smaller.\nAnd \"sooner\"."`, `"toolUseResult":"Error: x"`, "denied said Smaller.\nAnd \"sooner\"."},
		"sent back, with the harness's words": {`"is_error":true,"content":"` + strings.ReplaceAll(PlanSaid, "\n", `\n`) + `The last one was rejected by the team."`, `"toolUseResult":"Error: x"`, "denied said The last one was rejected by the team."},
		"stopped":                             {`"is_error":true,"content":"` + denied + `"`, `"toolUseResult":"Error: x"`, "denied " + denied},
		"printed by a tool":                   {`"content":"` + strings.ReplaceAll(PlanSaid, "\n", `\n`) + `x"`, `"toolUseResult":{"plan":"x"}`, "ok " + PlanSaid + "x"},
	} {
		r := parse(tst, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c",`+c.result+`}]},`+c.extra+`}`, false)[0].Result
		got := r.Status + " "
		switch {
		case r.Approved != nil && r.Text == "" && r.Approved.Sum == call.Proposal.Sum:
			got += "approved same"
		case r.Approved != nil && r.Text == "":
			got += "approved other"
		case r.Said != nil:
			got += "said " + r.Said.Text
		default:
			got += r.Text
		}
		if got != c.want {
			tst.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A call that the user's Interrupt ended wasn't refused, though Claude Code's words
// begin as for one that was. The rows are as 2.1.332 and 2.1.358 write them, and
// tool_result_meta is what the latter prints.
func TestStopped(tst *testing.T) {
	const refusal = "The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). STOP what you are doing and wait for the user to tell you how to proceed."
	const line = "this call was stopped while running, not refused before it ran"
	const running = refusal + " Correction to the text above: " + line + ". It may have run in part or in full."
	block := func(id, text string, failed bool) string {
		return fmt.Sprintf(`{"type":"tool_result","tool_use_id":%q,"is_error":%v,"content":%q}`, id, failed, text)
	}
	for name, c := range map[string]struct{ blocks, extra, want string }{
		"running, by its words":         {block("c", running, true), `"toolDenialKind":"user-rejected"`, "stopped"},
		"not begun, as filed":           {block("c", refusal, true), `"toolDenialBeforeRun":true,"toolCallEnded":"stopped_before_run"`, "stopped"},
		"not begun, as printed":         {block("c", refusal, true), `"tool_result_meta":[{"id":"x","call_ended":""},{"id":"c","call_ended":"stopped_before_run"}]`, "stopped"},
		"refused":                       {block("c", refusal, true), `"toolDenialKind":"user-rejected"`, "denied"},
		"another one stopped":           {block("c", refusal, true), `"tool_result_meta":[{"id":"x","call_ended":"stopped_before_run"}]`, "denied"},
		"refused, with a word on it":    {block("c", refusal+" To tell you how to proceed, the user said:\nSay that "+line+".", true), `"toolDenialKind":"user-rejected"`, "denied"},
		"refused by a rule":             {block("c", "Permission for this tool use was denied. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). Try a different approach.", true), `"toolDenialKind":"permission-rule"`, "denied"},
		"a refused plan":                {block("c", "The agent proposed a plan that was rejected by the user. The user chose to stay in plan mode.", true), `"x":1`, "denied"},
		"interrupted":                   {block("c", "[Request interrupted by user for tool use]", true), `"x":1`, "denied"},
		"failed, and printed the words": {block("c", "Exit code 1\nconst line = \""+line+"\"", true), `"toolCallEnded":"completed"`, "error"},
		"failed on the words alone":     {block("c", line, true), `"x":1`, "error"},
		"failed, and printed a refusal": {block("c", "Exit code 1\n"+running, true), `"x":1`, "error"},
		"failed on something rejected":  {block("c", "error: the push was rejected", true), `"x":1`, "error"},
		"ended by itself":               {block("c", "x", true), `"toolCallEnded":"completed"`, "error"},
		"no error":                      {block("c", running, false), `"toolCallEnded":"stopped_during_run"`, "ok"},
		"of two, which isn't said":      {block("c", refusal, true) + "," + block("d", "x", true), `"toolCallEnded":"stopped_before_run"`, "denied error"},
		"of two, each marked by itself": {block("c", refusal, true) + "," + block("d", "x", true), `"tool_result_meta":[{"id":"c","call_ended":"stopped_before_run"}]`, "stopped error"},
	} {
		var got []string
		for _, e := range parse(tst, `{"type":"user","message":{"content":[`+c.blocks+`]},`+c.extra+`}`, false) {
			got = append(got, e.Result.Status)
		}
		if strings.Join(got, " ") != c.want {
			tst.Errorf("%s: %q, want %q", name, got, c.want)
		}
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

// A box writes its own session file. Terminal codes that another stripping turns
// into nothing must not leave the parser without an event.
func TestNotificationOfCodesOnly(tst *testing.T) {
	row := `{"type":"user","origin":{"kind":"task-notification"},"message":{"content":"<task-notification><tool-use-id>\u001b\u001b[0m[0m</tool-use-id></task-notification>"}}`
	if got := parse(tst, row, false); len(got) != 1 || got[0].Notice == nil {
		tst.Error(got)
	}
}

// The rows are as 2.1.358 wrote them, shortened to what is read.
func TestNotificationEscapes(tst *testing.T) {
	const agent = `<task-notification>\n<task-id>a84cac2a24e124a4f</task-id>\n<tool-use-id>toolu_01XyoRpLUWdJ3Js5MiRqZ7gC</tool-use-id>\n<status>completed</status>\n<summary>Agent \"Report with escape test line\" finished</summary>\n<result>**Bold** and ` + "`code &lt;T&gt; &amp;&amp; x`" + `\nliteral entity: &amp;lt;b&amp;gt; and &amp;amp;\nquotes: \"double\" 'single'\n&lt;/result&gt; and &lt;result&gt; and &lt;summary&gt;\n- last point</result>\n</task-notification>`
	const command = `<task-notification>\n<task-id>b8012d2bi</task-id>\n<tool-use-id>toolu_018bjxpFD2DsDxudctNMrbjV</tool-use-id>\n<status>failed</status>\n<summary>Background command \"Check a &lt; b &amp;&amp; c &gt; d &amp;lt; end\" failed with exit code 3</summary>\n</task-notification>`
	const said = "**Bold** and `code <T> && x`\nliteral entity: &lt;b&gt; and &amp;\nquotes: \"double\" 'single'\n</result> and <result> and <summary>\n- last point"
	const ended = `Background command "Check a < b && c > d &lt; end" failed with exit code 3`
	older := func(report string) string {
		return `<task-notification><tool-use-id>c</tool-use-id><status>completed</status><result>` + report + `</result></task-notification>`
	}
	for name, c := range map[string]struct{ prompt, want string }{
		"report":              {agent, said},
		"summary":             {command, ended},
		"older, tag":          {older("Use <b> and &lt; here."), "Use <b> and &lt; here."},
		"older, ampersand":    {older("a && b, &lt; and R&D"), "a && b, &lt; and R&D"},
		"older, entity":       {older("&nbsp; and &amp;"), "&nbsp; and &amp;"},
		"nothing to unescape": {older("Done."), "Done."},
	} {
		queued := parse(tst, `{"type":"attachment","attachment":{"type":"queued_command","commandMode":"task-notification","origin":{"kind":"task-notification","producer":"session-task"},"prompt":"`+c.prompt+`"}}`, false)
		if len(queued) != 1 || queued[0].Task == nil || queued[0].Task.Text != c.want {
			tst.Errorf("%s, queued: %+v", name, queued)
		}
		// The row that begins a turn gives the same event.
		row := parse(tst, `{"type":"user","origin":{"kind":"task-notification"},"message":{"content":"`+c.prompt+`"}}`, false)
		if len(row) != 1 || row[0].Task == nil || !reflect.DeepEqual(row[0].Task, queued[0].Task) {
			tst.Errorf("%s, row: %+v", name, row)
		}
	}
	// Without an ID there's only the summary.
	bare := userText("<task-notification><summary>a &lt; b</summary></task-notification>", "prompt", false)
	if len(bare) != 1 || bare[0].Notice == nil || bare[0].Notice.Text != "a < b" {
		tst.Error(bare)
	}
}

func TestSubagentDescription(tst *testing.T) {
	for summary, want := range map[string]string{
		`Agent "Check the links" finished`:                                    "Check the links",
		`Agent "Say "hi"" is waiting on its own background work`:              `Say "hi"`,
		`Agent "Docs" failed: the model "x" finished`:                         "Docs",
		`Agent "Say "x" finished" finished`:                                   `Say "x" finished`,
		`Agent "a &lt; b &amp;&amp; c" finished`:                              "a < b && c",
		`Agent "Docs" was stopped by Claude`:                                  "Docs",
		`Agent "Docs" is working again: another agent (a1) sent it a message`: "Docs",
		`Background command "Agent" completed (exit code 0)`:                  "",
		`Agent "Docs" did something new`:                                      "",
	} {
		for _, result := range []string{"", "<result>report</result>"} {
			note := "<task-notification><task-id>a0123456789abcdef</task-id><summary>" + summary + "</summary>" + result + "</task-notification>"
			if got := userText(note, "prompt", false)[0].Task; got.Desc != want {
				tst.Errorf("%s: %q, want %q", summary, got.Desc, want)
			}
		}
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

// The prompts a user message stands for, for matching a box's live echoes:
// a queued prompt's source, a merged row's earlier sends and then its own ID.
func TestPromptSends(tst *testing.T) {
	const a, b, c = "11111111-2222-4333-8444-555555555555", "22222222-2222-4333-8444-555555555555", "33333333-2222-4333-8444-555555555555"
	image := `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AQID"}}`
	queued := func(fields string) string {
		return `{"type":"attachment","uuid":"` + c + `","attachment":{"type":"queued_command",` + fields + `,"timestamp":"2026-12-20T15:10:41.253Z"}}`
	}
	var many []string
	for i := range 1799 {
		many = append(many, fmt.Sprintf("%08x-2222-4333-8444-555555555555", i))
	}
	manyJSON, _ := json.Marshal(append(slices.Clone(many), "not-an-id", ""))
	for _, tc := range []struct {
		name, row, text string
		images          int
		sends           []string
	}{
		// As stream-json writes a prompt queued mid-turn: blocks, a source ID, no origin.
		{"queued text", queued(`"prompt":[{"type":"text","text":"second prompt"}],"source_uuid":"` + a + `","commandMode":"prompt","rowSource":"local"`), "second prompt", 0, []string{a}},
		{"queued image", queued(`"prompt":[{"type":"text","text":"look"},` + image + `],"source_uuid":"` + a + `","commandMode":"prompt"`), "look", 1, []string{a}},
		{"queued image only", queued(`"prompt":[` + image + `],"source_uuid":"` + a + `"`), "", 1, []string{a}},
		// Blocks keep their boundaries: two halves of a tag aren't a notification.
		{"queued split tag", queued(`"prompt":[{"type":"text","text":"<task-"},{"type":"text","text":"notification> is this correct?"},` + image + `],"source_uuid":"` + a + `"`), "<task-\nnotification> is this correct?", 1, []string{a}},
		{"queued human string", queued(`"prompt":"typed","origin":{"kind":"human"},"source_uuid":"` + a + `"`), "typed", 0, []string{a}},
		{"queued human without ID", queued(`"prompt":"typed","origin":{"kind":"human"}`), "typed", 0, nil},
		{"queued without ID", queued(`"prompt":[{"type":"text","text":"x"}],"commandMode":"prompt"`), "", 0, nil},
		{"queued damaged ID", queued(`"prompt":[{"type":"text","text":"x"}],"source_uuid":"` + a + `x"`), "", 0, nil},
		{"queued from an agent", queued(`"prompt":[{"type":"text","text":"x"}],"source_uuid":"` + a + `","origin":{"kind":"agent"}`), "", 0, nil},
		{"queued shell", queued(`"prompt":[{"type":"text","text":"x"}],"source_uuid":"` + a + `","commandMode":"shell"`), "", 0, nil},
		// The mode must be absent or exactly "prompt".
		{"queued mode false", queued(`"prompt":"x","source_uuid":"` + a + `","commandMode":false`), "", 0, nil},
		{"queued mode null", queued(`"prompt":"x","source_uuid":"` + a + `","commandMode":null`), "", 0, nil},
		{"queued mode empty", queued(`"prompt":"x","source_uuid":"` + a + `","commandMode":""`), "", 0, nil},
		{"queued string", queued(`"prompt":"x","source_uuid":"` + a + `"`), "x", 0, []string{a}},
		// An empty or damaged prompt is never read from the older fields.
		{"queued empty list", queued(`"prompt":[],"content":"older","source_uuid":"` + a + `"`), "", 0, nil},
		{"queued empty list, text", queued(`"prompt":[],"text":"<task-notification><summary>s</summary></task-notification>","source_uuid":"` + a + `"`), "", 0, nil},
		{"queued null", queued(`"prompt":null,"content":"older","source_uuid":"` + a + `"`), "", 0, nil},
		{"queued number", queued(`"prompt":5,"content":"older","source_uuid":"` + a + `"`), "", 0, nil},
		{"queued object", queued(`"prompt":{},"text":"older","source_uuid":"` + a + `"`), "", 0, nil},
		// Without a prompt, the older fields: content, then text.
		{"queued content", queued(`"content":"older","source_uuid":"` + a + `"`), "older", 0, []string{a}},
		{"queued text field", queued(`"content":"","text":"oldest","source_uuid":"` + a + `"`), "oldest", 0, []string{a}},
		// Prompts that started together are one row: the earlier sends, then its own ID.
		{"merged", `{"type":"user","uuid":"` + c + `","mergedSendUuids":["` + a + `","` + b + `"],"message":{"role":"user","content":[{"type":"text","text":"B\n"},` + image + `,{"type":"text","text":"C"}]}}`, "B\n\nC", 1, []string{a, b, c}},
		{"merged many", `{"type":"user","uuid":"` + c + `","mergedSendUuids":` + string(manyJSON) + `,"message":{"content":[{"type":"text","text":"many"}]}}`, "many", 0, append(slices.Clone(many), c)},
		{"plain", `{"type":"user","uuid":"` + c + `","message":{"content":[{"type":"text","text":"one"}]}}`, "one", 0, []string{c}},
		{"plain string", `{"type":"user","uuid":"` + c + `","message":{"content":"one"}}`, "one", 0, []string{c}},
		{"no ID", `{"type":"user","message":{"content":"one"}}`, "one", 0, nil},
		// An ID given twice counts once, at its last place: the row's own ID stays last.
		{"own ID as alias", `{"type":"user","uuid":"` + c + `","mergedSendUuids":["` + c + `","` + c + `"],"message":{"content":"one"}}`, "one", 0, []string{c}},
		{"repeated alias", `{"type":"user","uuid":"` + c + `","mergedSendUuids":["` + a + `","` + b + `","` + a + `"],"message":{"content":"one"}}`, "one", 0, []string{b, a, c}},
		{"damaged ID", `{"type":"user","uuid":"` + c + `x","mergedSendUuids":[7,"` + a + `"],"message":{"content":"one"}}`, "one", 0, []string{a}},
	} {
		events := parse(tst, tc.row, false)
		if tc.text == "" && tc.images == 0 {
			if len(events) != 0 {
				tst.Errorf("%s: %+v", tc.name, events)
			}
			continue
		}
		if len(events) != 1 || events[0].User == nil {
			tst.Errorf("%s: %+v", tc.name, events)
			continue
		}
		u := events[0].User
		if u.Source != "prompt" || u.Text != tc.text || len(u.Images) != tc.images || !slices.Equal(u.Sends, tc.sends) {
			tst.Errorf("%s: %q %d images, sends %d %q…", tc.name, u.Text, len(u.Images), len(u.Sends), u.Sends[:min(2, len(u.Sends))])
		}
		if strings.HasPrefix(tc.name, "queued") && events[0].TS.Format(time.RFC3339Nano) != "2026-12-20T15:10:41.253Z" {
			tst.Errorf("%s: stamped %v", tc.name, events[0].TS)
		}
	}
	// Only a message of several texts and nothing else keeps them apart.
	for content, want := range map[string][]t.Part{
		`[{"type":"text","text":"A\n\n"},{"type":"text","text":"\u001b[1mB\u001b[0m\n"},{"type":"text","text":""},{"type":"text","text":"C\n"}]`: {{Text: "A\n"}, {Text: "B"}, {}, {Text: "C\n"}},
		`[{"type":"text","text":"A\n"},{"type":"text","text":"<pasted_content id=\"1\">\nB\n</pasted_content>\n"},{"type":"text","text":"C"}]`:   nil,
		`[{"type":"text","text":"<pasted_content id=\"1\">\nA"},{"type":"text","text":"B</pasted_content>"}]`:                                    nil,
		`[{"type":"text","text":"A"}]`: nil,
		`"A\nB"`:                       nil,
		`[{"type":"text","text":"A\n"},` + image + `]`:                                          nil,
		`[{"type":"text","text":"A\n"},{"type":"tool_result","tool_use_id":"t","content":"B"}]`: nil,
		`[{"type":"text","text":"A\n"},{"type":"text","text":"B\n"},{"type":"a new kind"}]`:     nil,
	} {
		events := parse(tst, `{"type":"user","uuid":"`+c+`","mergedSendUuids":["`+a+`","`+b+`"],"message":{"content":`+content+`}}`, false)
		if len(events) == 0 || events[0].User == nil || !slices.Equal(events[0].User.Parts, want) {
			tst.Errorf("%s: %+v", content, events)
		}
	}
	// A long queued prompt is mapped in one pass over its blocks.
	blocks := slices.Repeat([]string{`{"type":"text","text":"` + strings.Repeat("x", 64) + `"}`}, 2048)
	row, err := t.Decode([]byte(queued(`"prompt":[` + strings.Join(blocks, ",") + `],"source_uuid":"` + a + `"`)))
	if err != nil {
		tst.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	events := Parse(row, t.Context{})
	runtime.ReadMemStats(&after)
	if len(events) != 1 || len(events[0].User.Text) != 2048*65-1 || after.TotalAlloc-before.TotalAlloc > 4<<20 {
		tst.Errorf("2,048 blocks: %d events, %d bytes allocated", len(events), after.TotalAlloc-before.TotalAlloc)
	}
	// A tool result row stands for no prompt.
	events = parse(tst, `{"type":"user","uuid":"`+c+`","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":"A"}]}}`, false)
	if len(events) != 1 || events[0].Result == nil {
		tst.Errorf("tool result: %+v", events)
	}
}

var oldPasteOpen = regexp.MustCompile(`(?m)(^|\n)<pasted_content id="([0-9a-f]+)">\n?`)

// unwrapByCopying is unwrapPastes written to be read: it searches and copies the
// rest of the text for every tag, so it is only fit for short text.
func unwrapByCopying(s string, exact bool) string {
	if !strings.Contains(s, "<pasted_content ") {
		return s
	}
	if exact {
		s = strings.Trim(s, "\r\n")
	}
	for start := 0; start < len(s); {
		m := oldPasteOpen.FindStringSubmatchIndex(s[start:])
		if m == nil {
			break
		}
		for i := range m {
			m[i] += start
		}
		a := "</pasted_content id=\"" + s[m[4]:m[5]] + "\">"
		b := "</pasted_content>"
		rest := s[m[1]:]
		end := strings.Index(rest, a)
		closeLen := len(a)
		if j := strings.Index(rest, b); j >= 0 && (end < 0 || j < end) {
			end = j
			closeLen = len(b)
		}
		if end < 0 {
			start = m[1]
			continue
		}
		inner := strings.TrimSuffix(rest[:end], "\n")
		prefix := s[m[2]:m[3]]
		s = s[:m[0]] + prefix + inner + rest[end+closeLen:]
		start = m[0] + len(prefix) + len(inner)
	}
	if exact {
		return s
	}
	return strings.TrimSpace(s)
}

// Random runs of whole and broken tags: nested, unclosed, closed and crossed.
func TestUnwrapPastesKeepsItsOutput(tst *testing.T) {
	pieces := []string{
		`<pasted_content id="a">`, `<pasted_content id="1f">`, `<pasted_content id="A">`, `<pasted_content id="">`, `<pasted_content `,
		`</pasted_content>`, `</pasted_content id="a">`, `</pasted_content id="1f">`, `</pasted_content id="A">`, `</pasted_content`,
		"\n", "\n", "\n", "\r", " ", "x", "é", "\xff", `">`, "<",
	}
	random := rand.New(rand.NewPCG(1, 2))
	changed := 0
	for range 20_000 {
		var b strings.Builder
		for range random.IntN(16) {
			b.WriteString(pieces[random.IntN(len(pieces))])
		}
		s := b.String()
		for _, exact := range []bool{false, true} {
			want := unwrapByCopying(s, exact)
			if got := unwrapPastes(s, exact); got != want {
				tst.Fatalf("exact=%t %q:\n got %q\nwant %q", exact, s, got, want)
			}
			if want != s {
				changed++
			}
		}
	}
	tst.Logf("%d of 40000 cases changed the text", changed)
	if changed < 10_000 {
		tst.Fatalf("only %d cases changed the text", changed)
	}
}

// parseWithin parses a row and fails if that allocates more than 256 times the
// row's size, or takes more than 5 s of processor time. Time on the processor,
// unlike time on the clock, barely grows when the machine is busy.
func parseWithin(tst *testing.T, row string) []t.Event {
	tst.Helper()
	v, err := t.Decode([]byte(row))
	if err != nil {
		tst.Fatal(err)
	}
	processor := func() time.Duration {
		var u syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
			tst.Fatal(err)
		}
		return time.Duration(u.Utime.Nano() + u.Stime.Nano())
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := processor()
	events := Parse(v, t.Context{})
	took := processor() - start
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	tst.Logf("row of %d KiB: %d KiB allocated, %v", len(row)>>10, allocated>>10, took)
	if allocated > uint64(256*len(row)) {
		tst.Fatalf("allocated %d bytes for a row of %d", allocated, len(row))
	}
	if took > 5*time.Second {
		tst.Fatalf("took %v", took)
	}
	return events
}

// Each size is one at which work that grows with its square breaks a limit, and
// still does no harm to the machine while doing it.
func TestHostileRows(tst *testing.T) {
	blocks := func(n int) string { return strings.Repeat(`{"type":"tool_result"},`, n-1) + `{"type":"tool_result"}` }
	// A toolUseResult copied to every result: 16 KiB of this takes 250 MiB.
	tst.Run("patch and many results", func(tst *testing.T) {
		row := func(n int) string {
			return `{"type":"user","toolUseResult":{"structuredPatch":[` + strings.Repeat(`{},`, 16<<10/6) + `{}]},"message":{"content":[` + blocks(n) + `]}}`
		}
		events := parseWithin(tst, row(350))
		if len(events) != 350 || slices.ContainsFunc(events, func(e t.Event) bool { return e.Result.Diff != nil }) {
			tst.Fatal("several results must not share the row's toolUseResult")
		}
		if events = parseWithin(tst, row(1)); len(events) != 1 || events[0].Result.Diff == nil {
			tst.Fatal("a lone result has the row's toolUseResult")
		}
	})
	// The row's keys, read through again for every block.
	for _, c := range []struct{ name, kind, block string }{
		{"keys and many results", "user", `{"type":"tool_result"}`},
		{"keys and many thoughts", "assistant", `{"type":"thinking"}`},
	} {
		tst.Run(c.name, func(tst *testing.T) {
			parseWithin(tst, `{"type":"`+c.kind+`",`+strings.Repeat(`"k":0,`, 1<<19/6)+`"message":{"content":[`+strings.Repeat(c.block+",", 1<<19/len(c.block))+c.block+`]}}`)
		})
	}
	for _, c := range []struct {
		name, unit string
		size       int
	}{
		{"unclosed pastes", `<pasted_content id=\"a\">\n`, 2 << 20},
		{"closed pastes", `<pasted_content id=\"a\">\nx</pasted_content>\n`, 256 << 10},
	} {
		tst.Run(c.name, func(tst *testing.T) {
			parseWithin(tst, `{"type":"user","message":{"content":"`+strings.Repeat(c.unit, c.size/len(c.unit))+`"}}`)
		})
	}
}

// Claude Code's own rows of an Interrupt, and of a resume after one, aren't
// anyone's words. The same words from the user, or a model, are.
func TestInterrupted(tst *testing.T) {
	row := func(typ, marks, text string) string {
		return fmt.Sprintf(`{"type":%q,%s"message":{"content":[{"type":"text","text":%q}]}}`, typ, marks, text)
	}
	const plain, tool = "[Request interrupted by user]", "[Request interrupted by user for tool use]"
	for name, c := range map[string]struct{ row, want string }{
		"file":           {row("user", `"rowSource":"harness",`, plain), "notice interrupted"},
		"for a tool":     {row("user", `"rowSource":"harness",`, tool), "notice interrupted"},
		"older CLI":      {row("user", `"interruptedMessageId":"msg_1",`, plain), "notice interrupted"},
		"live":           {row("user", `"parent_tool_use_id":null,`, plain), "notice interrupted"},
		"typed":          {row("user", `"rowSource":"local","promptSource":"sdk",`, plain), "user"},
		"typed, live":    {row("user", `"parent_tool_use_id":null,"isReplay":true,`, plain), "user"},
		"typed, no mark": {row("user", "", plain), "user"},
		"other words":    {row("user", `"rowSource":"harness",`, "go on"), "user"},
		"no response":    {row("assistant", `"isApiErrorMessage":false,`, "No response requested."), "text"},
		"synthetic":      {strings.Replace(row("assistant", `"isApiErrorMessage":false,`, "No response requested."), `"content"`, `"model":"<synthetic>","content"`, 1), ""},
		"an API error":   {strings.Replace(row("assistant", `"isApiErrorMessage":true,`, "No response requested."), `"content"`, `"model":"<synthetic>","content"`, 1), "text"},
		"synthetic else": {strings.Replace(row("assistant", "", "You've hit your limit"), `"content"`, `"model":"<synthetic>","content"`, 1), "text"},
	} {
		var got []string
		for _, e := range parse(tst, c.row, false) {
			if e.Notice != nil {
				got = append(got, "notice "+e.Notice.Code)
			} else {
				got = append(got, string(e.Kind))
			}
		}
		if s := strings.Join(got, ","); s != c.want {
			tst.Errorf("%s: %q, want %q", name, s, c.want)
		}
	}
}

// Claude Code's own records that say nothing to the reader aren't shown.
func TestOwnRecordsAreLeftOut(tst *testing.T) {
	for _, kind := range strings.Fields("api-request-route data-flow-records data-flow-incomplete derived-from artifact-autoreact-ledger call-started") {
		if events := parseWithin(tst, `{"type":"`+kind+`","sessionId":"s"}`); len(events) != 0 {
			tst.Error(kind, events)
		}
	}
	const chosen = `"type":"user","message":{"role":"user","content":"<command-name>/model</command-name>\n<command-args>big</command-args>"}}`
	if events := parseWithin(tst, `{"noCommandRan":true,`+chosen); len(events) != 0 {
		tst.Error("a model that a program chose:", events)
	}
	if events := parse(tst, `{`+chosen, false); len(events) != 1 {
		tst.Error("a model that the user typed:", events)
	}
}

// A skill, or a command that is a prompt, shows as it was typed. Claude Code files
// it in tags, as measured with 2.1.332 and 2.1.358, in a terminal and with
// stream-json. The user can write the same tags, which stay.
func TestRanCommand(tst *testing.T) {
	const name, noted = "<command-message>hail</command-message>\n<command-name>/hail</command-name>", "the vole\n\n[noclip] Files the user attached"
	args := func(s string) string { return name + "\n<command-args>" + s + "</command-args>" }
	quoted := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	row := func(content any, more string) string {
		return `{"type":"user"` + more + `,"message":{"role":"user","content":` + quoted(content) + `}}`
	}
	list := []map[string]string{{"type": "text", "text": args("x")}}
	for i, c := range []struct{ row, want, source string }{
		{row(args("the vole"), ""), "/hail the vole", "prompt"},
		{row(args("the vole"), `,"origin":{"kind":"human"},"turnOrigin":"human"`), "/hail the vole", "prompt"},
		{row(name, ""), "/hail", "prompt"},
		{row(args(""), ""), "/hail", "prompt"},
		{row(args("two\nlines </command-args> <b>"), ""), "/hail two\nlines </command-args> <b>", "prompt"},
		{row(args(noted), ""), "/hail " + noted, "prompt"},
		// Without words, what noclip wrote stays apart, as it was sent.
		{row(args(t.AttachedNote+", saved"), ""), "/hail\n\n" + t.AttachedNote + ", saved", "prompt"},
		{row(args("1 comment on files. "+t.CommentsNote), ""), "/hail\n\n1 comment on files. " + t.CommentsNote, "prompt"},
		{row(args("12 comments on files. "+t.CommentsNote+"\n\n1. /a\n\n"+t.AttachedNote), ""), "/hail\n\n12 comments on files. " + t.CommentsNote + "\n\n1. /a\n\n" + t.AttachedNote, "prompt"},
		{row(args("about "+t.AttachedNote), ""), "/hail about " + t.AttachedNote, "prompt"},
		{row(strings.ReplaceAll(args("Ann"), "hail", "mcp__srv__greet"), ""), "/mcp__srv__greet Ann", "prompt"},
		{row("<command-name>/usage</command-name>\n            <command-message>usage</command-message>\n            <command-args></command-args>", ""), "/usage", "command"},
		// The user's words.
		{row(list, ""), args("x"), "prompt"},
		{row(list, `,"promptSource":"sdk"`), args("x"), "prompt"},
		{row(args("x"), `,"origin":{"kind":"human"},"promptSource":"typed"`), args("x"), "prompt"},
		{row(args("x")+" why?", ""), args("x") + " why?", "prompt"},
		{row(name+" why?", ""), name + " why?", "prompt"},
		{row(name+"</command-args>", ""), name + "</command-args>", "prompt"},
		{row("<command-message>hail</command-message>", ""), "<command-message>hail</command-message>", "prompt"},
		{row("I see "+args("x"), ""), "I see " + args("x"), "prompt"},
	} {
		events := parse(tst, c.row, false)
		if len(events) != 1 || events[0].User == nil || events[0].User.Text != c.want || events[0].User.Source != c.source {
			tst.Errorf("%d: %s gives %s, want %q", i, c.row, quoted(events), c.want)
		}
	}
}
