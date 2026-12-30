package codex

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

func TestSlash(t *testing.T) {
	for text, want := range map[string]string{
		"/compact": "compact compact||", "/compact ": "compact compact||", "/compact the API": " compact|the API",
		"/review": "review review|", "/review the\n tests ": "review review|the\n tests", "/reviews": " reviews|",
		"/tidy\tup": " tidy|up", "/ship:it now": " ship:it|now", "/home/jo": "", "/home/jo is full": "", "/": "", "/ review": "", "a /review": "", " /review": "", "review": "",
	} {
		name, rest, ok := Slash(text)
		got := ""
		if ok {
			got = TurnOf(text) + " " + name + "|" + rest
		} else if TurnOf(text) != "" {
			got = "a turn"
		}
		if got != strings.TrimSuffix(want, "|") && got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

func TestCommandLines(t *testing.T) {
	compact, err := CompactLine(id(1), thread)
	if want := `{"id":"thread/compact/start:` + id(1) + `","method":"thread/compact/start","params":{"threadId":"` + thread + `"}}` + "\n"; err != nil || string(compact.Bytes) != want || compact.ID != id(1) {
		t.Errorf("%s (%v)", compact.Bytes, err)
	}
	for of, target := range map[string]string{"": `{"type":"uncommittedChanges"}`, " \n": `{"type":"uncommittedChanges"}`, "the\ntests": `{"instructions":"the\ntests","type":"custom"}`} {
		line, err := ReviewLine(id(1), thread, of)
		if want := `{"id":"review/start:` + id(1) + `","method":"review/start","params":{"target":` + target + `,"threadId":"` + thread + `"}}` + "\n"; err != nil || string(line.Bytes) != want {
			t.Errorf("%s (%v), want %s", line.Bytes, err, want)
		}
		// What the box didn't take goes back on hold as what it was.
		if got, want := PromptText(line.Bytes), strings.TrimSpace("/review "+strings.TrimSpace(of)); got != want || TurnOf(got) != Review {
			t.Errorf("a review of %q reads %q", of, got)
		}
	}
	if PromptText(compact.Bytes) != "/compact" {
		t.Error("a compact doesn't read as one")
	}
	skill := Skill{"tidy", "/w/.codex/skills/tidy/SKILL.md"}
	item := `{"name":"tidy","path":"/w/.codex/skills/tidy/SKILL.md","type":"skill"}`
	prompt, err := PromptLine(id(1), thread, "/tidy up", &skill, "", "")
	steers, err2 := SteerLine(id(1), thread, "a", "/tidy up", &skill)
	for _, line := range []adapter.Line{prompt, steers} {
		if err != nil || err2 != nil || !strings.Contains(string(line.Bytes), `"input":[{"text":"/tidy up","text_elements":[],"type":"text"},`+item+`]`) || PromptText(line.Bytes) != "/tidy up" {
			t.Errorf("%s (%v, %v)", line.Bytes, err, err2)
		}
	}
	list, err := SkillsLine(id(1), "/w", 2)
	if err != nil || !strings.Contains(string(list.Bytes), `"params":{"cwds":["/w"]}`) || !strings.Contains(string(list.Bytes), `"id":"skills/list/2:`+id(1)) {
		t.Errorf("%s (%v)", list.Bytes, err)
	}
	for what, f := range map[string]func() (adapter.Line, error){
		"compact's thread": func() (adapter.Line, error) { return CompactLine(id(1), "") },
		"compact's line":   func() (adapter.Line, error) { return CompactLine("1", thread) },
		"review's thread":  func() (adapter.Line, error) { return ReviewLine(id(1), "x", "") },
		"review's words":   func() (adapter.Line, error) { return ReviewLine(id(1), thread, "\xff") },
		"skill's name":     func() (adapter.Line, error) { return PromptLine(id(1), thread, "a", &Skill{"", "/a"}, "", "") },
		"skill's path":     func() (adapter.Line, error) { return PromptLine(id(1), thread, "a", &Skill{"a", "a"}, "", "") },
		"steered skill":    func() (adapter.Line, error) { return SteerLine(id(1), thread, "a", "a", &Skill{"a", ""}) },
		"folder of a list": func() (adapter.Line, error) { return SkillsLine(id(1), "w", 0) },
	} {
		if line, err := f(); err == nil {
			t.Errorf("without a good %s: %s", what, line.Bytes)
		}
	}
}

func TestSkills(t *testing.T) {
	skill := func(name, path, scope, more string) string {
		return fmt.Sprintf(`{"name":%q,"path":%q,"scope":%q,"description":"For %s.\nLong words for the model.","pluginId":null%s}`, name, path, scope, name, more)
	}
	list := strings.Join([]string{
		skill("shape", "/h/.codex/skills/.system/shape/SKILL.md", "system", `,"enabled":true,"interface":{"shortDescription":"Shapes it"}`),
		skill("tidy", "/w/.codex/skills/tidy/SKILL.md", "repo", `,"enabled":true`),
		skill("tidy", "/h/.codex/skills/tidy/SKILL.md", "user", `,"enabled":true`),
		skill("off", "/h/.codex/skills/off/SKILL.md", "user", `,"enabled":false`),
		skill("review", "/h/.codex/skills/review/SKILL.md", "user", `,"enabled":true`),
		skill("two words", "/h/.codex/skills/two/SKILL.md", "user", `,"enabled":true`),
		skill("nowhere", "SKILL.md", "user", `,"enabled":true`),
		skill("ship", "/h/.codex/skills/ship/SKILL.md", "user", `,"enabled":true,"interface":null`),
	}, ",")
	out := decode(t, adapter.Input{Session: thread, Stdout: []byte(`{"id":"skills/list/0:` + id(2) + `","result":{"data":[{"cwd":"/w","errors":[],"skills":[` + list + `]}]}}` + "\n")})
	want := `{"commands":[{"name":"tidy","description":"For tidy.","own":true,"files":true,"path":"/w/.codex/skills/tidy/SKILL.md"},` +
		`{"name":"ship","description":"For ship.","own":true,"files":true,"path":"/h/.codex/skills/ship/SKILL.md"},` +
		`{"name":"compact","description":"Shorten the conversation so far, to free up context.","bare":true,"alone":true},` +
		`{"name":"review","hint":"[what to look at]","description":"Review the uncommitted changes, or what you name.","alone":true},` +
		`{"name":"shape","description":"Shapes it","files":true,"path":"/h/.codex/skills/.system/shape/SKILL.md"}]}`
	if len(out.Observations) != 1 || out.Observations[0].Kind != "commands" || string(out.Observations[0].Payload) != want {
		t.Errorf("%+v\n%s", out.Observations, out.Observations[0].Payload)
	}
	// One that can't say is asked again, a few times. Then it has its own two alone, so that none that
	// may have gone is used. An answer to an earlier question changes nothing, nor does a second one.
	for _, says := range []string{`"error":{"code":-32600,"message":"unknown variant"}`, `"result":{"data":{}}`} {
		answer := func(n int, says string) string {
			return fmt.Sprintf(`{"id":"skills/list/%d:%s",%s}`+"\n", n, id(2), says)
		}
		good := `"result":{"data":[{"skills":[` + skill("tidy", "/w/tidy/SKILL.md", "repo", `,"enabled":true`) + `]}]}`
		in, lists := "", ""
		for i, step := range []struct {
			says   string
			listed bool
			asks   int
			lists  string // what the last answer had listed
		}{
			{answer(0, good), true, 0, "3 commands"},
			{`{"method":"skills/changed","params":{}}` + "\n", false, 1, ""},
			{answer(0, good), false, 1, ""},
			{answer(1, says), false, 2, ""},
			{answer(1, good), false, 2, ""},
			{answer(2, says), false, 3, ""},
			{answer(3, says), true, 3, "2 commands"},
			{answer(3, good), true, 3, ""},
			{`{"method":"skills/changed","params":{}}` + "\n", false, 4, ""},
			{answer(4, says), false, 5, ""},
			{answer(5, good), true, 5, "3 commands"},
		} {
			in += step.says
			out := decode(t, adapter.Input{Session: thread, Stdout: []byte(in)})
			listed, asks := Lists(out.State)
			var all []string
			for _, o := range out.Observations {
				if o.Kind == "commands" {
					all = append(all, fmt.Sprint(strings.Count(string(o.Payload), `"name"`), " commands"))
				}
			}
			now := strings.Join(all, ", ")
			got := strings.TrimPrefix(strings.TrimPrefix(now, lists), ", ")
			if lists = now; listed != step.listed || asks != step.asks || got != step.lists || len(out.Faults) > 0 {
				t.Errorf("%s, step %d: listed %v, asked %d, lists %q: %+v", says, i, listed, asks, got, out.Faults)
			}
		}
	}
	changed := `{"method":"skills/changed","params":{}}` + "\n"
	at := decode(t, adapter.Input{Checkpoint: adapter.Checkpoint{Stdout: out.Stdout, Version: out.Version, State: out.State}, Session: thread, Stdout: []byte(changed + changed)})
	if listed, changes := Lists(at.State); listed || changes != 2 || len(at.Observations) > 0 {
		t.Errorf("after changes: listed %v, %d changes, %+v", listed, changes, at.Observations)
	}
	if listed, changes := Lists(out.State); !listed || changes != 0 {
		t.Errorf("listed %v, %d changes", listed, changes)
	}
}

// A skill that has gone stays known by its name, until there is one again.
func TestKeepGone(t *testing.T) {
	a, b, c := SlashCommand{Name: "a", Path: "/a", Own: true}, SlashCommand{Name: "b", Path: "/b", Description: "B"}, SlashCommand{Name: "a", Path: "/other/a"}
	list := KeepGone([]SlashCommand{a, b, {Name: Compact}}, []SlashCommand{{Name: Review}})
	if want := []SlashCommand{{Name: Review}, {Name: "a", Path: "/a", Gone: true}, {Name: "b", Path: "/b", Gone: true}}; !slices.Equal(list, want) {
		t.Errorf("%+v", list)
	}
	if list = KeepGone(list, []SlashCommand{c}); !slices.Equal(list, []SlashCommand{c, {Name: "b", Path: "/b", Gone: true}}) {
		t.Errorf("%+v", list)
	}
	// Also where there's no room for more that can be used.
	var many []SlashCommand
	for i := range maxSkills {
		many = append(many, SlashCommand{Name: fmt.Sprint("s", i), Path: "/s"})
	}
	if list = KeepGone([]SlashCommand{a}, many); len(list) != maxSkills+1 || !list[maxSkills].Gone {
		t.Errorf("%d, %+v", len(list), list[len(list)-1])
	}
	// The longest gone are the first to be forgotten.
	many = many[:0]
	for i := range maxGone {
		many = append(many, SlashCommand{Name: fmt.Sprint("s", i), Path: "/s"})
	}
	list = KeepGone(KeepGone(many, []SlashCommand{a}), nil)
	if len(list) != maxGone || list[0].Name != "a" || list[maxGone-1].Name != fmt.Sprint("s", maxGone-2) {
		t.Errorf("%d, %+v", len(list), list[len(list)-1])
	}
}

// What Codex says of a compact and a review, as measured with 0.180.0 and 0.177.3, however the
// reads were cut. A review's inner turn is none of the thread's, and never ends.
func TestCommandTurns(t *testing.T) {
	reply := func(method string, n int, rest string) string {
		return fmt.Sprintf(`{"id":"%s:%s",%s}`+"\n", method, id(n), rest)
	}
	const refused = `"error":{"code":-32600,"message":"thread not found"}`
	counts := `{"method":"thread/tokenUsage/updated","params":{"threadId":"` + thread + `","turnId":"one"}}` + "\n"
	runs := steerItem(thread, "started", `{"type":"commandExecution","id":"i"}`) + counts
	compacts := steerItem(thread, "started", `{"type":"contextCompaction","id":"i"}`)
	ok := reply("thread/compact/start", 3, `"result":{}`)
	began := reply("review/start", 3, `"result":{"turn":{"id":"one","status":"inProgress"},"reviewThreadId":"`+thread+`"}`)
	for name, c := range map[string]struct {
		says, want string
		between    bool   // a message can go in at the end
		names      string // what an Interrupt of "one" has to name then
	}{
		"compact":              {ok + steerTurn("one", "inProgress") + compacts, "turn(one) receipt3compact(one)", false, "one"},
		"compact, not begun":   {ok, "", false, "one"},
		"compact, no item":     {ok + steerTurn("one", "inProgress"), "turn(one)", false, "one"},
		"compact, at once cut": {ok + steerTurn("one", "inProgress") + steerTurn("one", "interrupted"), "turn(one) receipt3compact(one) result(one)", false, "one"},
		"after another turn":   {ok + steerTurn("one", "inProgress") + runs + steerTurn("one", "completed") + steerTurn("two", "inProgress") + strings.Replace(compacts, "one", "two", 1), "turn(one) result(one) turn(two) receipt3compact(two)", false, "one"},
		"answered late":        {steerTurn("one", "inProgress") + compacts + ok + counts, "turn(one) receipt3compact(one)", false, "one"},
		"answered at its end":  {steerTurn("one", "inProgress") + compacts + steerTurn("one", "completed") + ok + steerTurn("two", "inProgress") + runs, "turn(one) result(one) receipt3compact(one) turn(two)", true, "one"},
		"Codex's own compact":  {steerTurn("one", "inProgress") + runs + compacts + runs, "turn(one)", true, "one"},
		"compact, refused":     {reply("thread/compact/start", 3, refused) + steerTurn("one", "inProgress") + runs, "declined3() turn(one)", true, "one"},
		"compact, over":        {ok + steerTurn("one", "inProgress") + compacts + steerTurn("one", "completed") + steerTurn("two", "inProgress") + runs, "turn(one) receipt3compact(one) result(one) turn(two)", true, "one"},
		"nothing in a compact": {ok + steerTurn("one", "inProgress") + compacts + runs, "turn(one) receipt3compact(one)", false, "one"},
		"review":               {began, "receipt3review(one)", false, "one?"},
		"nothing in a review":  {began + steerTurn("in", "inProgress") + runs, "receipt3review(one)", false, "in"},
		"review, over":         {began + steerTurn("in", "inProgress") + steerTurn("one", "interrupted") + steerTurn("two", "inProgress") + runs, "receipt3review(one) result(one) turn(two)", true, "one"},
		"the inner one ends":   {began + steerTurn("in", "inProgress") + steerTurn("in", "completed") + steerTurn("one", "completed"), "receipt3review(one) result(one)", false, "one"},
		"another in a review":  {began + steerTurn("in", "inProgress") + steerTurn("two", "inProgress"), "receipt3review(one) turn(two)", false, "in"},
		"another in a compact": {ok + steerTurn("one", "inProgress") + compacts + steerTurn("two", "inProgress"), "turn(one) receipt3compact(one) turn(two)", false, "one"},
		"review, refused":      {reply("review/start", 3, refused) + steerTurn("one", "inProgress") + runs, "declined3() turn(one)", true, "one"},
	} {
		for _, parts := range [][]string{{c.says}, strings.SplitAfter(strings.TrimSuffix(c.says, "\n")+"\n", "\n")} {
			var got []string
			var at adapter.Checkpoint
			for _, part := range parts {
				out := decode(t, adapter.Input{Checkpoint: at, Session: thread, Stdout: []byte(part)})
				at = adapter.Checkpoint{Stdout: at.Stdout + out.Stdout, Version: out.Version, State: out.State}
				last := adapter.Observation{}
				for _, o := range out.Observations {
					var p struct{ Command string }
					json.Unmarshal(o.Payload, &p)
					s := o.Kind
					if o.Correlation != "" {
						s += strings.TrimLeft(o.Correlation[len(o.Correlation)-4:], "0")
					}
					got = append(got, s+p.Command+"("+o.Turn+")")
					if o.End == last.End && o.Ordinal != last.Ordinal+1 || o.End != last.End && o.Ordinal != 0 {
						t.Errorf("%s: %s is the %d. of its frame", name, o.Kind, o.Ordinal)
					}
					last = o
				}
			}
			names, told := OpenTurn(at.State, "one")
			if !told {
				names += "?"
			}
			if s := strings.Join(got, " "); s != c.want || BetweenSteps(at.State) != c.between || names != c.names {
				t.Errorf("%s in %d reads: %s, between steps %v, an Interrupt names %s", name, len(parts), s, BetweenSteps(at.State), names)
			}
		}
	}
	if names, told := OpenTurn(nil, "one"); names != "one" || !told {
		t.Error("a hub that knows nothing names another turn")
	}
}

const (
	reviewRow    = `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"r","item":{"type":"EnteredReviewMode","id":"e","target":{"type":"custom","instructions":"the tests"},"user_facing_hint":"the tests"}}}` + "\n"
	reviewedRow  = `{"type":"response_item","payload":{"type":"message","id":"u","role":"user","content":[{"type":"input_text","text":"<user_action>\n  <context>User initiated a review task."}],"internal_chat_message_metadata_passthrough":{"turn_id":"r","content_item_kinds":["unknown"]}}}` + "\n"
	compactedRow = `{"type":"compacted","payload":{"message":"A summary","resume_metadata":{"last_started_turn_id":%q}}}` + "\n"
	endedRow     = `{"type":"event_msg","payload":{"type":%q,"turn_id":%q,"reason":"interrupted","error":{"message":"too long"}}}` + "\n"
)

// A command's row has the name of the line that it went as, by which the app knows its own message.
// A /compact that did nothing is in no file, so it stands above how it ended.
func TestViewCommands(t *testing.T) {
	named := func(p *page, i int, line string) {
		t.Helper()
		if uid := p.entries[i].Events[0].UID; uid != adapter.UID(line)+":0" {
			t.Errorf("entry %d is named %s", i, uid)
		}
	}
	p := newPage(t)
	p.begun = map[string]Begun{"r": {id(1), Review}, "c": {id(2), Compact}, "f": {id(3), Compact}, "s": {id(4), Compact}, "q": {id(5), Review}}
	p.live("item/started", `{"item":{"type":"enteredReviewMode","id":"e","review":"the tests"}}`)
	p.file(reviewRow)
	p.read()
	p.is("> /review the tests")
	named(p, 0, id(1))
	sent := func(p *page, i int, line string) {
		t.Helper()
		if u := p.entries[i].Events[0].User; u == nil || !slices.Equal(u.Sends, []string{line}) {
			t.Errorf("entry %d isn't the message of line %s: %+v", i, line, u)
		}
	}
	sent(p, 0, id(1))
	// What the reviewer is told and writes meanwhile isn't the conversation's.
	p.live("item/started", `{"item":{"type":"userMessage","id":"x","clientId":null}}`)
	p.item("started", "draft", "")
	p.delta("draft", `{"findings":[`)
	p.is("> /review the tests")
	p.live("item/completed", `{"item":{"type":"exitedReviewMode","id":"o","review":"All good."}}`)
	p.item("completed", "msg", "All good.")
	p.is("> /review the tests | All good.")
	p.file(reviewedRow, filedMessage("msg", "All good."))
	p.live("turn/completed", `{"turn":{"id":"r","status":"completed"}}`)
	p.read()
	p.is("> /review the tests | All good.")
	p.item("started", "m", "")
	p.delta("m", "Next")
	p.is("> /review the tests | All good. | Next…")
	p.live("turn/completed", `{"turn":{"id":"n","status":"completed"}}`)

	p = newPage(t)
	p.begun = map[string]Begun{"c": {id(2), Compact}, "f": {id(3), Compact}, "s": {id(4), Compact}, "q": {id(5), Review}}
	p.file(fmt.Sprintf(compactedRow, "c"), fmt.Sprintf(endedRow, "task_complete", "f"), fmt.Sprintf(endedRow, "turn_aborted", "s"),
		fmt.Sprintf(endedRow, "turn_aborted", "q"), fmt.Sprintf(endedRow, "turn_aborted", "other"), fmt.Sprintf(compactedRow, "other"))
	p.read()
	p.is(" | > /compact!failed | > /compact!interrupted | !interrupted | !interrupted | ")
	if b := p.entries[0].Events[0].Boundary; b == nil || b.Type != "compaction" {
		t.Error("the compact isn't told", b)
	}
	named(p, 0, id(2))
	named(p, 1, id(3))
	named(p, 2, id(4))
	sent(p, 1, id(3))
	// The same as another reader finds it in the file later, and as it's read back.
	var all []string
	for _, e := range p.entries {
		again, err := p.v.OlderEntry(t.Context(), p.v.gen, e.ID)
		if err != nil || wire(t, again) != wire(t, e) {
			t.Errorf("read back: %s (%v), was %s", wire(t, again), err, wire(t, e))
		}
		all = append(all, e.Events[0].UID)
	}
	late := NewView(at(p.home), thread)
	if _, _, err := late.Refresh(t.Context(), Said{Begun: p.begun}); err != nil {
		t.Fatal(err)
	}
	u, _ := late.Since(0)
	if says(u.Entries) != says(p.entries) || u.Entries[1].Events[0].UID != all[1] {
		t.Error("a reload shows", says(u.Entries))
	}
}

// A skill's message has two parts in the row that names it.
func TestViewSkill(t *testing.T) {
	p := newPage(t)
	p.file(strings.Replace(promptRow, `"Again"`, `"/tidy up"`, 1), strings.Replace(strings.Replace(fmt.Sprintf(completedRow, id(1)), `"Again"`, `"/tidy up"`, 1), `}]}}}`, `},{"type":"skill","name":"tidy","path":"/w/SKILL.md"}]}}}`, 1))
	p.read()
	p.is("> /tidy up")
	if uid := p.entries[0].Events[0].UID; uid != adapter.UID(id(1))+":0" {
		t.Error("named", uid)
	}
}
