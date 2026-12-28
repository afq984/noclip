package claude

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// kinds keeps the observations of the given kinds, in order.
func kinds(obs []Observation, names ...string) []Observation {
	var out []Observation
	for _, o := range obs {
		if slices.Contains(names, o.Kind) {
			out = append(out, o)
		}
	}
	return out
}

// openAt is the key of the turn open at a frame's end, from a trace's turn facts.
func openAt(facts []Observation, end int64) string {
	key := ""
	for _, o := range facts {
		if o.End > end {
			break
		}
		switch o.Kind {
		case "turn":
			key = o.Turn
		case "result":
			key = ""
		}
	}
	return key
}

// Every command_lifecycle frame is a receipt for the prompt its command_uuid
// names, with its state and session, and the turn open when it arrived.
func TestReceipts(t *testing.T) {
	for _, name := range []string{"merge", "interrupt-queued", "busy-tool", "stop-cancel", "withdraw-queued", "fresh"} {
		out := trace(t, name)
		got, _ := decodeAs(t, out)
		facts := turnFacts(got)
		var want []Observation
		for _, l := range lines(out, `"type":"command_lifecycle"`) {
			ordinal := 0
			if slices.ContainsFunc(facts, func(o Observation) bool { return o.Kind == "turn" && o.End == l.end }) {
				ordinal = 1 // after the turn the started prompt opens
			}
			want = append(want, obs(l.end, ordinal, "receipt", openAt(facts, l.end), l.f.str("command_uuid"),
				fmt.Sprintf(`{"session":%q,"state":%q}`, l.f.str("session_id"), l.f.str("state"))))
		}
		if got := kinds(got, "receipt"); len(want) == 0 || !reflect.DeepEqual(got, want) {
			t.Errorf("%s receipts:\n got %v\nwant %v", name, got, want)
		}
	}
	// A restart right after each receipt, before its turn opens or joins, decodes the same.
	out := trace(t, "merge")
	whole, _ := decodeAs(t, out)
	sid := lines(out, `"subtype":"init"`)[0].f.str("session_id")
	for _, l := range lines(out, `"type":"command_lifecycle"`) {
		first, _ := Decode(Input{Session: sid, Stdout: out[:l.end]})
		rest, _ := Decode(Input{Checkpoint: Checkpoint{Stdout: l.end, Version: first.Version, State: first.State}, Stdout: out[l.end:], StdoutEOF: true})
		if got := append(first.Observations, rest.Observations...); !reflect.DeepEqual(got, whole) {
			t.Errorf("restart after the receipt ending at %d decodes differently", l.end)
		}
	}
	// A prompt cancelled while queued is never started: Stop now's cancel_queued, and a withdrawal.
	for name, count := range map[string]int{"stop-cancel": 2, "withdraw-queued": 1} {
		got, _ := decodeAs(t, trace(t, name))
		states := map[string][]string{}
		for _, o := range kinds(got, "receipt") {
			var p struct{ State string }
			json.Unmarshal(o.Payload, &p)
			states[o.Correlation] = append(states[o.Correlation], p.State)
		}
		cancelled := 0
		for _, s := range states {
			if slices.Equal(s, []string{"queued", "cancelled"}) {
				cancelled++
			}
		}
		if cancelled != count {
			t.Errorf("%s: %d cancelled before starting, want %d: %v", name, cancelled, count, states)
		}
	}
}

// Receipts are facts about the frame, whatever the job wrote: a prompt it never
// sent is still reported, one reported twice gives two receipts at their own ends.
func TestReceiptEdges(t *testing.T) {
	never := LineID("b", "s", "never")
	frame := `{"type":"command_lifecycle","command_uuid":"` + never + `","state":"queued","session_id":"` + session + `"}`
	o, _ := Decode(Input{Session: session, Stdout: frames(frame, frame)})
	n := int64(len(frame) + 1)
	want := []Observation{obs(n, 0, "receipt", "", never, `{"session":"`+session+`","state":"queued"}`),
		obs(2*n, 0, "receipt", "", never, `{"session":"`+session+`","state":"queued"}`)}
	if !reflect.DeepEqual(o.Observations, want) {
		t.Errorf("receipts:\n got %v\nwant %v", o.Observations, want)
	}
	// Absent, empty and unreadable fields stay apart.
	for fields, want := range map[string]string{
		`"command_uuid":"x","state":"queued"`:                          `{"invalid":["command_uuid"],"state":"queued"}`,
		`"command_uuid":null,"state":""`:                               `{"invalid":["command_uuid"],"state":""}`,
		`"state":7,"session_id":"` + session + `x"`:                    `{"invalid":["state","session_id"]}`,
		`"command_uuid":"` + never + `","session_id":null,"state":"x"`: `{"invalid":["session_id"],"state":"x"}`,
		`"command_uuid":"` + never + `"`:                               `{}`,
	} {
		o, _ := Decode(Input{Session: session, Stdout: frames(`{"type":"command_lifecycle",` + fields + `}`)})
		if len(o.Observations) != 1 || string(o.Observations[0].Payload) != want || (o.Observations[0].Correlation == never) != strings.Contains(fields, never) {
			t.Errorf("%s: %v, want %s", fields, o.Observations, want)
		}
	}
}

// Control replies are summarized, and each entry of their lists is its own observation.
func TestControls(t *testing.T) {
	const offers = `[{"name":"deep-research","description":"Deep research harness — fan-out web searches, fetch sources, adversarially verify claims, synthesize a cited report. (dynamic workflow)"},` +
		`{"name":"dataviz","description":"Use this skill whenever you are about to create ANY chart, graph, plot, dashboard, or data visualization, in ANY output medium — an HTML or React artifact, inline SVG, plotting code in any library ("}]`
	for name, want := range map[string][]string{
		"interrupt-queued": {`control  int-2 {"still_queued":1,"subtype":"success"}`, `listed  59973cae-b55b-438a-98d9-812d69939dfc {"list":"still_queued"}`},
		// A withdrawal's reply says whether it cancelled; the second, after the first, didn't.
		"withdraw-queued": {`control  cx-1 {"cancelled":true,"subtype":"success"}`, `control  cx-2 {"cancelled":false,"subtype":"success"}`},
	} {
		out := trace(t, name)
		got, _ := decodeAs(t, out)
		init := lines(out, `"type":"control_response"`)[0].f
		var r fields
		json.Unmarshal(init["response"], &r)
		want = append([]string{`control  ` + r.str("request_id") + ` {"account":{"apiKeySource":"ANTHROPIC_API_KEY","apiProvider":"firstParty","tokenSource":"none"},` +
			`"commands":` + offers + `,"models":[{"value":"default","resolved":"model-x","name":"Default (recommended)","description":"Use the default model (currently model-x) · $4/$20 per Mtok","efforts":["low","medium","high","xhigh","max"]},` +
			`{"value":"model-x","resolved":"model-x","name":"model-x","description":"model-x· Best for everyday, complex tasks · $4/$20 per Mtok","efforts":["low","medium","high","xhigh","max"]}],"session_state":"idle","subtype":"success"}`}, want...)
		var s []string
		for _, o := range kinds(got, "control", "listed") {
			if o.Kind == "control" || string(o.Payload) != `{"list":"user_message_uuids"}` {
				s = append(s, fmt.Sprintf("%s %s %s %s", o.Kind, o.Question, o.Correlation, o.Payload))
			}
		}
		if !slices.Equal(s, want) {
			t.Errorf("%s:\n got %q\nwant %q", name, s, want)
		}
	}
	// Stop now's reply names both cancelled prompts.
	out := trace(t, "stop-cancel")
	got, _ := decodeAs(t, out)
	reply := lines(out, `"request_id":"int-c"`)[0]
	cancelled := lines(out, `"state":"cancelled"`)
	var at []Observation
	for _, o := range got {
		if o.End == reply.end {
			at = append(at, o)
		}
	}
	if want := []Observation{obs(reply.end, 0, "control", "", "int-c", `{"cancelled":2,"still_queued":0,"subtype":"success"}`),
		obs(reply.end, 1, "listed", "", cancelled[0].f.str("command_uuid"), `{"list":"cancelled"}`),
		obs(reply.end, 2, "listed", "", cancelled[1].f.str("command_uuid"), `{"list":"cancelled"}`)}; !reflect.DeepEqual(at, want) {
		t.Errorf("stop now:\n got %v\nwant %v", at, want)
	}
	// A reply naming 1,800 prompts in both lists: a small summary, then one
	// small observation per valid entry, in order, with its list and ordinal.
	var ids []string
	for i := range 1800 {
		ids = append(ids, LineID("b", "s", fmt.Sprint(i)))
	}
	cancelledIDs, _ := json.Marshal(append(slices.Clone(ids[:1099]), "not-an-id"))
	queuedIDs, _ := json.Marshal(ids[1099:])
	reply1800 := `{"type":"control_response","response":{"subtype":"success","request_id":"int-9","response":{"cancelled":` +
		string(cancelledIDs) + `,"still_queued":` + string(queuedIDs) + `}}}`
	o, _ := Decode(Input{Session: session, Stdout: frames(reply1800)})
	if len(o.Observations) != 1+1800 || string(o.Observations[0].Payload) != `{"cancelled":1100,"still_queued":701,"subtype":"success"}` {
		t.Fatalf("1,800 named: %d observations, first %+v", len(o.Observations), o.Observations[0])
	}
	for i, x := range o.Observations[1:] {
		list := map[bool]string{true: "cancelled", false: "still_queued"}[i < 1099]
		if all, _ := json.Marshal(x); len(all) > 512 || x.Kind != "listed" || x.Correlation != ids[i] || x.Ordinal != i+1 ||
			string(x.Payload) != `{"list":"`+list+`"}` {
			t.Fatalf("entry %d: %+v, %d bytes", i, x, len(all))
		}
	}
	// An error reply keeps its message, bounded.
	o, _ = Decode(Input{Session: session, Stdout: frames(`{"type":"control_response","response":{"subtype":"error","request_id":"r","error":"` + strings.Repeat("e", 300) + `"}}`)})
	if p := string(o.Observations[0].Payload); p != `{"error":"`+strings.Repeat("e", 256)+`","subtype":"error"}` {
		t.Errorf("error reply: %s", p)
	}
}

// A question in an open turn names its request and tool use; Interrupt
// withdraws it, and the withdrawal closes only that question.
func TestQuestions(t *testing.T) {
	out := trace(t, "question-withdrawn")
	got, st := decodeAs(t, out)
	ask, cancel := lines(out, `"subtype":"can_use_tool"`)[0], lines(out, `"type":"control_cancel_request"`)[0]
	var request fields
	json.Unmarshal(ask.f["request"], &request)
	key := turnFacts(got)[0].Turn
	input, _ := json.Marshal(json.RawMessage(request["input"]))
	want := []Observation{obs(ask.end, 0, "question", key, request.str("tool_use_id"), `{"input":`+string(input)+`,"needsUser":true,"tool_name":"AskUserQuestion"}`),
		obs(cancel.end, 0, "withdrawn", key, request.str("tool_use_id"), `{}`)}
	want[0].Question, want[1].Question = ask.f.str("request_id"), ask.f.str("request_id")
	if got := kinds(got, "question", "withdrawn", "request"); !reflect.DeepEqual(got, want) || len(st.Questions) != 0 {
		t.Errorf("withdrawn question:\n got %v\nwant %v", got, want)
	}
	// The harness prints the answer that it took, which closes its question.
	out = trace(t, "fresh")
	got, st = decodeAs(t, out)
	ask, answer := lines(out, `"subtype":"can_use_tool"`)[0], lines(out, `"behavior":"allow"`)[0]
	taken := obs(answer.end, 0, "answer", kinds(got, "question")[0].Turn, "toolu_3", `{"subtype":"success"}`)
	taken.Question = ask.f.str("request_id")
	if q := kinds(got, "question", "answer"); len(q) != 2 || q[0].Question != taken.Question || !reflect.DeepEqual(q[1], taken) || len(st.Questions) != 0 {
		t.Errorf("answered question: %v, want %v at last, open %v", q, taken, st.Questions)
	}
}

func TestQuestionOutcomes(t *testing.T) {
	q := func(id, toolUse, input string) string {
		return `{"type":"control_request","request_id":"` + id + `","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"` + toolUse + `","input":` + input + `,"requires_user_interaction":true}}`
	}
	cancel := func(id string) string { return `{"type":"control_cancel_request","request_id":"` + id + `"}` }
	started := `{"type":"command_lifecycle","command_uuid":"` + session + `","state":"started"}`
	a, b := LineID("q", "q", "a"), LineID("q", "q", "b")
	big := `{"x":"` + strings.Repeat("x", 1<<20) + `"}`
	for name, c := range map[string]struct {
		frames []string
		kinds  string
	}{
		"in a turn":             {[]string{started, q(a, "toolu_1", `{}`)}, "turn receipt question"},
		"outside a turn":        {[]string{q(a, "toolu_1", `{}`)}, "request"},
		"a request ID not UUID": {[]string{started, q("r-1", "toolu_1", `{}`)}, "turn receipt request"},
		"no tool use":           {[]string{started, q(a, "", `{}`)}, "turn receipt request"},
		"a long tool use":       {[]string{started, q(a, strings.Repeat("t", maxToolUse+1), `{}`)}, "turn receipt request"},
		"an input over 1 MiB":   {[]string{started, q(a, "toolu_1", big)}, "turn receipt request"},
		"another subtype":       {[]string{started, strings.Replace(q(a, "toolu_1", `{}`), "can_use_tool", "elicitation", 1)}, "turn receipt request"},
		"withdrawn":             {[]string{started, q(a, "toolu_1", `{}`), cancel(a)}, "turn receipt question withdrawn:matched"},
		"withdrawn twice":       {[]string{started, q(a, "toolu_1", `{}`), cancel(a), cancel(a)}, "turn receipt question withdrawn:matched withdrawn:unmatched"},
		"another withdrawn":     {[]string{started, q(a, "toolu_1", `{}`), cancel(b)}, "turn receipt question withdrawn:unmatched"},
		"withdrawn, bad ID":     {[]string{cancel("x")}, "withdrawn:unmatched"},
	} {
		o, _ := Decode(Input{Session: session, Stdout: frames(c.frames...)})
		var got []string
		for _, x := range o.Observations {
			k := x.Kind
			if k == "withdrawn" {
				k += map[bool]string{true: ":matched", false: ":unmatched"}[x.Turn != "" && x.Correlation == "toolu_1" && x.Question == a]
			}
			if k == "request" && x.Question != "" {
				k += ":with-question"
			}
			got = append(got, k)
		}
		if strings.Join(got, " ") != c.kinds {
			t.Errorf("%s: %q, want %q", name, got, c.kinds)
		}
	}
	// The 65th open question is unanswerable; the first 64 stay open.
	frames64 := []string{started}
	for i := range maxOpenQuestions + 1 {
		frames64 = append(frames64, q(LineID("q", "q", fmt.Sprint(i)), "toolu_1", `{}`))
	}
	o, _ := Decode(Input{Session: session, Stdout: frames(frames64...)})
	var st state
	json.Unmarshal(o.State, &st)
	if n := len(kinds(o.Observations, "question")); n != maxOpenQuestions || len(st.Questions) != maxOpenQuestions || o.Observations[len(o.Observations)-1].Kind != "request" {
		t.Errorf("65 questions: %d asked, %d open", n, len(st.Questions))
	}
	// A result closes its turn's questions.
	o, _ = Decode(Input{Checkpoint: Checkpoint{Stdout: o.Stdout, Version: o.Version, State: o.State}, Stdout: frames(`{"type":"result"}`)})
	var after state
	json.Unmarshal(o.State, &after)
	if o.Stdout != 18 || len(after.Questions) != 0 {
		t.Errorf("after the result: %d %v", o.Stdout, after.Questions)
	}
}

// Saved questions must belong to the open turn and be well formed.
func TestQuestionStateChecks(t *testing.T) {
	turn := `"opened":true,"turn":{"key":"at:0","start":0}`
	q := func(request string, toolUse []byte) string { // as saved: the tool use ID's bytes in base64
		return `{"request":"` + request + `","toolUse":"` + base64.StdEncoding.EncodeToString(toolUse) + `"}`
	}
	a, b := LineID("q", "q", "a"), LineID("q", "q", "b")
	var full, many []string
	for i := range maxOpenQuestions + 1 {
		many = append(many, q(LineID("q", "q", fmt.Sprint(i)), []byte("t")))
	}
	full = many[:maxOpenQuestions]
	for saved, valid := range map[string]bool{
		turn + `,"questions":[` + q(a, []byte("t")) + `]`:                             true,
		turn + `,"questions":[` + q(a, []byte("t")) + `,` + q(b, []byte("t")) + `]`:   true,
		turn + `,"questions":[` + strings.Join(full, ",") + `]`:                       true,
		turn + `,"questions":[` + q(a, bytes.Repeat([]byte("&"), maxToolUse)) + `]`:   true,
		`"opened":true,"questions":[` + q(a, []byte("t")) + `]`:                       false,
		turn + `,"questions":[` + q("x", []byte("t")) + `]`:                           false,
		turn + `,"questions":[` + q(a, nil) + `]`:                                     false,
		turn + `,"questions":[` + q(a, bytes.Repeat([]byte("t"), maxToolUse+1)) + `]`: false,
		turn + `,"questions":[` + q(a, []byte{0xff}) + `]`:                            false,
		turn + `,"questions":[` + q(a, []byte("t")) + `,` + q(a, []byte("u")) + `]`:   false,
		turn + `,"questions":[` + strings.Join(many, ",") + `]`:                       false,
	} {
		c := Checkpoint{Stdout: 9, Version: 1, State: []byte(`{"session":"` + session + `",` + saved + `}`)}
		o, _ := Decode(Input{Checkpoint: c, Stdout: frames(`{"type":"stream_event"}`)})
		if (o.Stdout != 0) != valid {
			t.Errorf("%.80s…: %+v", saved, o.Faults)
		}
	}
}

// The traces' lifecycle frames removed, and a restart between each init and
// its result: each listed prompt is named once, by the turn its result closes.
func TestMergedWithoutLifecycle(t *testing.T) {
	var kept []string
	for _, l := range strings.Split(strings.TrimSuffix(string(trace(t, "merge")), "\n"), "\n") {
		if !strings.Contains(l, `"type":"command_lifecycle"`) {
			kept = append(kept, l)
		}
	}
	out := frames(kept...)
	whole, _ := decodeAs(t, out)
	for _, init := range lines(out, `"subtype":"init"`) {
		first, _ := Decode(Input{Session: lines(out, `"subtype":"init"`)[0].f.str("session_id"), Stdout: out[:init.end]})
		rest, _ := Decode(Input{Checkpoint: Checkpoint{Stdout: init.end, Version: first.Version, State: first.State}, Stdout: out[init.end:], StdoutEOF: true})
		got := append(first.Observations, rest.Observations...)
		if facts := turnFacts(got); !reflect.DeepEqual(facts, turnFacts(whole)) {
			t.Errorf("restart at %d: %v", init.end, facts)
		}
	}
	named := map[string]string{}
	for _, o := range kinds(whole, "listed", "result") {
		if o.Kind == "listed" {
			if _, twice := named[o.Correlation]; twice {
				t.Errorf("%s listed twice", o.Correlation)
			}
			named[o.Correlation] = o.Turn
		}
	}
	results := kinds(whole, "result")
	if len(named) != 3 || len(results) != 2 || named["3fcbb3af-cdbc-4759-8fb9-5926be10b47d"] != results[1].Turn ||
		named["3e6f6292-34b5-4149-9ed7-d27ba8ff6368"] != results[1].Turn {
		t.Errorf("listed %v, results %v", named, results)
	}
}

// An initialize summary keeps the names that fit and says how many it left
// out; every summarized field keeps absent, empty and unreadable apart.
func TestControlSummary(t *testing.T) {
	reply := func(inner string) Observation {
		t.Helper()
		o, _ := Decode(Input{Session: session, Stdout: frames(`{"type":"control_response","response":{"subtype":"success","request_id":"r","response":{` + inner + `}}}`)})
		if len(o.Observations) == 0 {
			t.Fatalf("%.80s: no observation", inner)
		}
		return o.Observations[0]
	}
	long := strings.Repeat("n", maxName+1)
	for inner, want := range map[string]string{
		`"commands":[{"name":"aa","builtin":true},{"name":"bb"}]`: `{"commands":[{"name":"aa"},{"name":"bb","own":true}],"subtype":"success"}`,
		// A model has all that the entry says in the form expected, and its whole name.
		`"models":[{"value":"m1","displayName":"M","more":{}}]`: `{"models":[{"value":"m1","name":"M"}],"subtype":"success"}`,
		`"models":[{"value":"big","resolvedModel":"big-1","displayName":"Big","description":"Big 1.0 · For work · $4","supportedEffortLevels":["low",7,"--x","max"]}]`: `{"models":[{"value":"big","resolved":"big-1","name":"Big 1.0","description":"For work · $4","efforts":["low","max"]}],"subtype":"success"}`,
		`"models":[{"value":"m","resolvedModel":7,"displayName":[],"description":{},"supportedEffortLevels":"low"},"x",null,{"displayName":"N"},{"value":"--x"}]`:      `{"models":[{"value":"m","name":"m"}],"modelsOmitted":4,"subtype":"success"}`,
		`"models":[{"value":"m","displayName":"Default","description":"Use the default (Big 1.0) · $4"}]`:                                                              `{"models":[{"value":"m","name":"Default","description":"Use the default (Big 1.0) · $4"}],"subtype":"success"}`,
		`"applied":{"model":"big-1","effort":"low","ultracode":false}`:                                                                                                 `{"applied":{"model":"big-1","effort":"low"},"subtype":"success"}`,
		`"applied":{"model":"small-1","effort":null}`:                                                                                                                  `{"applied":{"model":"small-1"},"subtype":"success"}`,
		`"applied":[]`: `{"applied":{},"subtype":"success"}`,
		// What it changed to.
		`"model":"big-1"`:   `{"model":"big-1","subtype":"success"}`,
		`"model":["big-1"]`: `{"subtype":"success"}`,
		// Damaged entries and overlong names are counted, not named.
		`"commands":[{"name":"a"},"x",{"name":7},{"name":""},{"name":"` + long + `"},{}]`: `{"commands":[{"name":"a","own":true}],"commandsOmitted":5,"subtype":"success"}`,
		`"commands":[]`:   `{"commands":[],"subtype":"success"}`,
		`"commands":null`: `{"invalid":["commands"],"subtype":"success"}`,
		`"models":{}`:     `{"invalid":["models"],"subtype":"success"}`,
		// Only the account's kind.
		`"account":{"apiProvider":"firstParty","tokenSource":"x","subscriptionType":"s","email":"e@example.com","organization":"o"}`: `{"account":{"apiProvider":"firstParty","subscriptionType":"s","tokenSource":"x"},"subtype":"success"}`,
		`"account":{"apiProvider":5}`: `{"account":{"invalid":["apiProvider"]},"subtype":"success"}`,
		`"account":"x"`:               `{"invalid":["account"],"subtype":"success"}`,
		`"account":{}`:                `{"account":{},"subtype":"success"}`,
		// Lists are counted, empty ones as zero; a withdrawal's boolean as it is.
		`"cancelled":[],"still_queued":[]`:     `{"cancelled":0,"still_queued":0,"subtype":"success"}`,
		`"cancelled":true`:                     `{"cancelled":true,"subtype":"success"}`,
		`"cancelled":false`:                    `{"cancelled":false,"subtype":"success"}`,
		`"cancelled":null`:                     `{"invalid":["cancelled"],"subtype":"success"}`,
		`"cancelled":"true","still_queued":{}`: `{"invalid":["cancelled","still_queued"],"subtype":"success"}`,
		// Only a withdrawal's cancelled is a boolean; still_queued is always a list.
		`"cancelled":["` + session + `"],"still_queued":true`: `{"cancelled":1,"invalid":["still_queued"],"subtype":"success"}`,
		`"cancelled":[],"still_queued":false`:                 `{"cancelled":0,"invalid":["still_queued"],"subtype":"success"}`,
		// Absent, empty and unreadable fields in one frame.
		`"cancelled":[],"still_queued":null,"session_state":5,"commands":[]`: `{"cancelled":0,"commands":[],"invalid":["session_state","still_queued"],"subtype":"success"}`,
		// A name too long to keep, even one longer than the room, doesn't stop the names after it.
		`"commands":[{"name":"` + strings.Repeat("&", 12000) + `"},{"name":"good"}]`:                                                    `{"commands":[{"name":"good","own":true}],"commandsOmitted":1,"subtype":"success"}`,
		`"models":[{"value":"` + strings.Repeat("&", 12000) + `"},{"value":"` + strings.Repeat("&", maxWord+1) + `"},{"value":"good"}]`: `{"models":[{"value":"good","name":"good"}],"modelsOmitted":2,"subtype":"success"}`,
		`"session_state":""`: `{"session_state":"","subtype":"success"}`,
		`"session_state":5`:  `{"invalid":["session_state"],"subtype":"success"}`,
		``:                   `{"subtype":"success"}`,
	} {
		if o := reply(inner); string(o.Payload) != want {
			t.Errorf("%.100s:\n got %s\nwant %s", inner, o.Payload, want)
		}
	}
	for frame, want := range map[string]string{
		`{"type":"control_response","response":{"subtype":"error","request_id":"r","error":7}}`:  `{"invalid":["error"],"subtype":"error"}`,
		`{"type":"control_response","response":{"subtype":"error","request_id":"r","error":""}}`: `{"error":"","subtype":"error"}`,
	} {
		if o, _ := Decode(Input{Session: session, Stdout: frames(frame)}); string(o.Observations[0].Payload) != want {
			t.Errorf("%s: %s", frame, o.Observations[0].Payload)
		}
	}
	// Over the room: the first names in order, the rest counted, and the
	// whole observation within its bound.
	var commands, names []string
	for i := range 2000 {
		names = append(names, fmt.Sprintf("%04d%s", i, strings.Repeat("&", 60)))
		commands = append(commands, `{"name":"`+names[i]+`"}`)
	}
	o := reply(`"models":[{"value":"m1"}],"commands":[` + strings.Join(commands, ",") + `]`)
	var p struct {
		Commands        []SlashCommand
		CommandsOmitted int
		Models          []Model
		Bounded         bool
	}
	all, _ := json.Marshal(o)
	if json.Unmarshal(o.Payload, &p); len(all) > maxPayload || p.Bounded || len(p.Models) != 1 || len(p.Commands) == 0 ||
		len(p.Commands)+p.CommandsOmitted != 2000 || !slices.EqualFunc(p.Commands, names[:len(p.Commands)], named) {
		t.Errorf("2,000 commands: %d bytes, %d named, %d omitted", len(all), len(p.Commands), p.CommandsOmitted)
	}
	// A name of exactly 256 bytes is kept, one of 257 isn't.
	at, over := strings.Repeat("n", maxName), strings.Repeat("o", maxName+1)
	o = reply(`"commands":[{"name":"` + at + `"},{"name":"` + over + `"}]`)
	if want := `{"commands":[{"name":"` + at + `","own":true}],"commandsOmitted":1,"subtype":"success"}`; string(o.Payload) != want || maxName != 256 {
		t.Errorf("at and over the limit: %.80s", o.Payload)
	}
	// Models have a part of the room, so that the commands keep theirs.
	models := strings.Repeat(`{"value":"m","description":"`+strings.Repeat("d", 256)+`"},`, 2000)
	o = reply(`"models":[` + models + `{}],"commands":[{"name":"c"}]`)
	var many struct {
		Models        []Model
		ModelsOmitted int
		Commands      []SlashCommand
	}
	json.Unmarshal(o.Payload, &many)
	if list, _ := json.Marshal(many.Models); len(list) > maxModels || len(many.Models) < 50 || len(many.Models)+many.ModelsOmitted != 2001 || len(many.Commands) != 1 {
		t.Errorf("2,000 models: %d bytes, %d kept, %d omitted, %d commands", len(list), len(many.Models), many.ModelsOmitted, len(many.Commands))
	}
}

// Whether a question needs the user is kept only as the request says it. One
// that says it otherwise is damaged, and is refused.
func TestQuestionNeedsUser(t *testing.T) {
	started := `{"type":"command_lifecycle","command_uuid":"` + session + `","state":"started"}`
	a := LineID("q", "q", "a")
	for needs, want := range map[string]string{
		`,"requires_user_interaction":true`:   `question {"input":{},"needsUser":true,"tool_name":"T"}`,
		`,"requires_user_interaction":false`:  `permission {"tool_name":"T"}`,
		``:                                    `permission {"tool_name":"T"}`,
		`,"requires_user_interaction":null`:   `permission {"tool_name":"T"}`,
		`,"requires_user_interaction":"true"`: `permission {"tool_name":"T"}`,
		`,"requires_user_interaction":{}`:     `permission {"tool_name":"T"}`,
	} {
		ask := `{"type":"control_request","request_id":"` + a + `","request":{"subtype":"can_use_tool","tool_name":"T","tool_use_id":"toolu_1","input":{}` + needs + `}}`
		o, _ := Decode(Input{Session: session, Stdout: frames(started, ask)})
		if x := o.Observations[len(o.Observations)-1]; x.Kind+" "+string(x.Payload) != want {
			t.Errorf("%q: %s %s, want %s", needs, x.Kind, x.Payload, want)
		}
	}
}

// A request repeated while open is shown once more but tracked once, so one
// withdrawal closes it, across a restart too.
func TestRepeatedRequest(t *testing.T) {
	started := `{"type":"command_lifecycle","command_uuid":"` + session + `","state":"started"}`
	a := LineID("q", "q", "a")
	ask := func(toolUse string) string {
		return `{"type":"control_request","request_id":"` + a + `","request":{"subtype":"can_use_tool","tool_name":"T","tool_use_id":"` + toolUse + `","input":{},"requires_user_interaction":true}}`
	}
	cancel := `{"type":"control_cancel_request","request_id":"` + a + `"}`
	for _, second := range []string{"toolu_1", "toolu_2"} { // the same, and conflicting
		out := frames(started, ask("toolu_1"), ask(second), cancel, cancel)
		cut := int64(len(frames(started, ask("toolu_1"), ask(second))))
		first, _ := Decode(Input{Session: session, Stdout: out[:cut]})
		rest, _ := Decode(Input{Checkpoint: Checkpoint{Stdout: cut, Version: first.Version, State: first.State}, Stdout: out[cut:]})
		var got []string
		for _, x := range append(first.Observations, rest.Observations...)[2:] {
			got = append(got, fmt.Sprintf("%s %t %s %s", x.Kind, x.Turn != "", x.Correlation, x.Payload))
		}
		want := []string{`question true toolu_1 {"input":{},"needsUser":true,"tool_name":"T"}`, `request true ` + a + ` {"repeat":true,"subtype":"can_use_tool"}`,
			`withdrawn true toolu_1 {}`, `withdrawn false  {}`}
		if !slices.Equal(got, want) {
			t.Errorf("repeated with %s:\n got %q\nwant %q", second, got, want)
		}
	}
}

// Once a question is answered or withdrawn, a later answer or withdrawal matches
// nothing, also after a restart in between.
func TestQuestionClosesOnce(t *testing.T) {
	a := LineID("q", "q", "a")
	asked := frames(`{"type":"command_lifecycle","command_uuid":"`+session+`","state":"started"}`,
		`{"type":"control_request","request_id":"`+a+`","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"toolu_1","input":{},"requires_user_interaction":true}}`)
	answer := `{"type":"control_response","response":{"subtype":"success","request_id":"` + a + `","response":{"behavior":"allow","updatedInput":{}}}}`
	cancel := `{"type":"control_cancel_request","request_id":"` + a + `"}`
	for _, c := range []struct{ first, second, want string }{
		{answer, cancel, "answer true toolu_1, withdrawn false "},
		{cancel, answer, "withdrawn true toolu_1, control false " + a},
		{answer, answer, "answer true toolu_1, control false " + a},
	} {
		for _, reads := range [][][]byte{{frames(c.first, c.second)}, {frames(c.first), frames(c.second)}} {
			at := Checkpoint{}
			var got []string
			for _, more := range append([][]byte{asked}, reads...) {
				o, err := Decode(Input{Session: session, Checkpoint: at, Stdout: more})
				if err != nil {
					t.Fatal(err)
				}
				at = Checkpoint{at.Stdout + int64(len(more)), at.Stderr, o.Version, o.State}
				for _, x := range kinds(o.Observations, "answer", "withdrawn", "control") {
					got = append(got, fmt.Sprintf("%s %t %s", x.Kind, x.Turn != "", x.Correlation))
				}
			}
			if s := strings.Join(got, ", "); s != c.want {
				t.Errorf("got %q, want %q", s, c.want)
			}
		}
	}
}

// The state at every frame boundary fits its bound, even with the largest
// advertisement, 64 questions whose tool use IDs JSON escapes sixfold, and a
// full standard error tail; and a restart there decodes as the whole does.
func TestStateRoom(t *testing.T) {
	var model string
	for n := maxAdvert / 6; ; n-- { // '&' encodes in six bytes
		model = strings.Repeat("&", n)
		if d := (decoder{}); d.fits(&advert{Model: model, Mode: ModeNoAsk, Version: "2.1.332", Flags: []string{FlagLifecycle, FlagCancelQueued}}) {
			break
		}
	}
	lines := []string{`{"type":"system","subtype":"init","session_id":"` + session + `","model":"` + model + `","permissionMode":"` + ModeNoAsk +
		`","claude_code_version":"2.1.332","capabilities":["` + FlagLifecycle + `","` + FlagCancelQueued + `"],"user_message_uuids":["` + session + `"]}`}
	for i := range maxOpenQuestions {
		lines = append(lines, `{"type":"control_request","request_id":"`+LineID("q", "q", fmt.Sprint(i))+`","request":{"subtype":"can_use_tool","tool_name":"T","tool_use_id":"`+
			fmt.Sprintf("%s%02d", strings.Repeat("&", maxToolUse-2), i)+`","input":{},"requires_user_interaction":true}}`)
	}
	lines = append(lines, `{"type":"result","subtype":"success","is_error":false}`)
	out, stderr := frames(lines...), bytes.Repeat([]byte{0xff}, stderrTail)
	whole, err := Decode(Input{Session: session, Stdout: out, Stderr: stderr})
	if err != nil || whole.Stdout != int64(len(out)) || len(whole.Faults) > 0 || len(kinds(whole.Observations, "question")) != maxOpenQuestions {
		t.Fatalf("whole: %d of %d, %v %v", whole.Stdout, len(out), whole.Faults, err)
	}
	largest := 0
	for end := 0; end < len(out); {
		end += bytes.IndexByte(out[end:], '\n') + 1
		first, _ := Decode(Input{Session: session, Stdout: out[:end], Stderr: stderr})
		rest, _ := Decode(Input{Checkpoint: Checkpoint{Stdout: int64(end), Stderr: stderrTail, Version: first.Version, State: first.State}, Stdout: out[end:]})
		if first.Stdout != int64(end) || len(first.Faults)+len(rest.Faults) > 0 || !reflect.DeepEqual(append(first.Observations, rest.Observations...), whole.Observations) {
			t.Fatalf("restart at %d: consumed %d, %v %v", end, first.Stdout, first.Faults, rest.Faults)
		}
		largest = max(largest, len(first.State))
	}
	t.Logf("the largest state: %d bytes of %d", largest, MaxState)
}

// A question whose encoding is exactly 1 MiB is asked; one byte more makes it
// an unanswerable request.
func TestQuestionBound(t *testing.T) {
	started := `{"type":"command_lifecycle","command_uuid":"` + session + `","state":"started"}`
	decode := func(pad int) Observation {
		ask := `{"type":"control_request","request_id":"` + LineID("q", "q", "a") + `","request":{"subtype":"can_use_tool","tool_name":"T","tool_use_id":"toolu_1","input":{"x":"` +
			strings.Repeat("x", pad) + `"},"requires_user_interaction":true}}`
		o, _ := Decode(Input{Session: session, Stdout: frames(started, ask)})
		return o.Observations[len(o.Observations)-1]
	}
	size := func(o Observation) int { b, _ := json.Marshal(o); return len(b) }
	const bound = 1 << 20 // the design's
	pad := bound - 1000
	pad += bound - size(decode(pad))
	if o := decode(pad); o.Kind != "question" || size(o) != bound {
		t.Errorf("at the bound: %s of %d bytes", o.Kind, size(o))
	}
	if o := decode(pad + 1); o.Kind != "request" {
		t.Errorf("a byte over: %s", o.Kind)
	}
}

// The names get only the room the rest of the summary leaves: with every
// other field at its longest, the outcome and the first names are kept.
func TestControlSummaryRoom(t *testing.T) {
	amp := func(n int) string { return strings.Repeat("&", n) } // six bytes each, encoded
	var commands, names []string
	for i := range 240 {
		names = append(names, fmt.Sprintf("%03d%s", i, strings.Repeat("c", 250)))
		commands = append(commands, `{"name":"`+names[i]+`"}`)
	}
	frame := `{"type":"control_response","response":{"subtype":"error","request_id":"` + amp(128) + `","error":"` + amp(256) +
		`","response":{"session_state":"` + amp(64) + `","account":{"apiProvider":"` + amp(64) + `","apiKeySource":"` + amp(64) +
		`","tokenSource":"` + amp(64) + `","subscriptionType":"` + amp(64) + `"},"models":[{"value":"m"}],"commands":[` + strings.Join(commands, ",") + `]}}}`
	o, _ := Decode(Input{Session: session, Stdout: frames(frame)})
	var p struct {
		Subtype, Error  string
		Commands        []SlashCommand
		Models          []Model
		CommandsOmitted int
	}
	json.Unmarshal(o.Observations[0].Payload, &p)
	all, _ := json.Marshal(o.Observations[0])
	if len(all) > maxPayload || p.Subtype != "error" || p.Error != amp(256) || len(p.Models) != 1 || len(p.Commands) == 0 ||
		len(p.Commands)+p.CommandsOmitted != 240 || !slices.EqualFunc(p.Commands, names[:len(p.Commands)], named) {
		t.Errorf("%d bytes: %.200s…, %d named, %d omitted", len(all), o.Observations[0].Payload, len(p.Commands), p.CommandsOmitted)
	}
}

// Two open questions keep their own tool use IDs, saved and across a restart,
// whichever is withdrawn first.
func TestTwoQuestions(t *testing.T) {
	started := `{"type":"command_lifecycle","command_uuid":"` + session + `","state":"started"}`
	a, b := LineID("q", "q", "a"), LineID("q", "q", "b")
	ask := func(id, toolUse string) string {
		return `{"type":"control_request","request_id":"` + id + `","request":{"subtype":"can_use_tool","tool_name":"T","tool_use_id":"` + toolUse + `","input":{},"requires_user_interaction":true}}`
	}
	cancel := func(id string) string { return `{"type":"control_cancel_request","request_id":"` + id + `"}` }
	first, _ := Decode(Input{Session: session, Stdout: frames(started, ask(a, "toolu_a"), ask(b, "toolu_b"))})
	var st state
	json.Unmarshal(first.State, &st)
	if want := []openQuestion{{a, []byte("toolu_a")}, {b, []byte("toolu_b")}}; !reflect.DeepEqual(st.Questions, want) {
		t.Errorf("saved: %+v", st.Questions)
	}
	rest, _ := Decode(Input{Checkpoint: Checkpoint{Stdout: first.Stdout, Version: first.Version, State: first.State}, Stdout: frames(cancel(b), cancel(a))})
	var got []string
	for _, o := range rest.Observations {
		got = append(got, o.Question+" "+o.Correlation)
	}
	if want := []string{b + " toolu_b", a + " toolu_a"}; !slices.Equal(got, want) {
		t.Errorf("withdrawn: %q, want %q", got, want)
	}
}

// A question's input is kept as given: absent, null or a value, beside an
// unreadable tool name.
func TestQuestionInput(t *testing.T) {
	started := `{"type":"command_lifecycle","command_uuid":"` + session + `","state":"started"}`
	for input, want := range map[string]string{
		``:              `{"invalid":["tool_name"]}`,
		`,"input":null`: `{"input":null,"invalid":["tool_name"]}`,
		`,"input":{}`:   `{"input":{},"invalid":["tool_name"]}`,
	} {
		ask := `{"type":"control_request","request_id":"` + LineID("q", "q", "a") + `","request":{"subtype":"can_use_tool","tool_name":5,"tool_use_id":"toolu_1"` + input + `}}`
		o, _ := Decode(Input{Session: session, Stdout: frames(started, ask)})
		if x := o.Observations[len(o.Observations)-1]; x.Kind != "question" || string(x.Payload) != want {
			t.Errorf("%q: %s %s, want %s", input, x.Kind, x.Payload, want)
		}
	}
}

// A request for permission is told apart from the agent's own questions, in a
// turn and between turns, and is never an open question. Anything else keeps
// the kind it had.
func TestPermissionRequest(t *testing.T) {
	started := `{"type":"command_lifecycle","command_uuid":"` + session + `","state":"started"}`
	a := LineID("q", "q", "a")
	for _, c := range []struct {
		turn                 bool
		subtype, tool, needs string
		kind                 string
	}{
		{true, "can_use_tool", "Bash", "", "permission"},
		{false, "can_use_tool", "Bash", "", "permission"},
		{false, "can_use_tool", "mcp__x__y", `,"requires_user_interaction":false`, "permission"},
		{true, "can_use_tool", "AskUserQuestion", "", "question"},
		{true, "can_use_tool", "ExitPlanMode", "", "question"},
		{true, "can_use_tool", "Bash", `,"requires_user_interaction":true`, "question"},
		{true, "can_use_tool", "Bash", `,"requires_user_interaction":0`, "permission"},
		{false, "can_use_tool", "AskUserQuestion", "", "request"},
		{true, "can_use_tool", "", "", "question"},
		{false, "elicitation", "Bash", "", "request"},
	} {
		in := []string{`{"type":"control_request","request_id":"` + a + `","request":{"subtype":"` + c.subtype + `","tool_name":"` + c.tool +
			`","tool_use_id":"toolu_1","input":{},"decision_reason":"why"` + c.needs + `}}`}
		if c.turn {
			in = append([]string{started}, in...)
		}
		o, _ := Decode(Input{Session: session, Stdout: frames(in...)})
		x := o.Observations[len(o.Observations)-1]
		var st state
		json.Unmarshal(o.State, &st)
		if x.Kind != c.kind || (len(st.Questions) == 1) != (c.kind == "question") {
			t.Errorf("%+v: %s, %d open", c, x.Kind, len(st.Questions))
		}
		if want := `{"decision_reason":"why","tool_name":"` + c.tool + `"}`; c.kind == "permission" &&
			(x.Question != a || (x.Turn != "") != c.turn || string(x.Payload) != want) {
			t.Errorf("%+v: %+v %s", c, x, x.Payload)
		}
	}
}

func TestBrokenControl(t *testing.T) {
	o, err := Decode(Input{Session: session, Stdout: frames(`{"type":"control_cancel_request"}`)})
	if err != nil || len(o.Observations) != 0 {
		t.Errorf("unrecognized cancellation: %+v %v", o, err)
	}
	for _, raw := range []string{`{"type":"control_response","response":null}`, `{"type":"control_response","response":{"request_id":"r","error":7}}`} {
		o, err := Decode(Input{Session: session, Stdout: frames(raw)})
		if err != nil || len(o.Observations) != 1 || o.Observations[0].Kind != "fault" {
			t.Errorf("%s: %+v %v", raw, o, err)
		}
	}
}
