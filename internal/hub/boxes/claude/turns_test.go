package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// decodeAs decodes a whole trace for the job whose session is the trace's own.
func decodeAs(t *testing.T, out []byte) ([]Observation, state) {
	t.Helper()
	f := struct {
		SessionID string `json:"session_id"`
	}{session}
	for _, l := range bytes.Split(out, []byte("\n")) {
		if bytes.Contains(l, []byte(`"subtype":"init"`)) && json.Unmarshal(l, &f) == nil {
			break
		}
	}
	o, err := Decode(Input{Session: f.SessionID, Stdout: out, StdoutEOF: true})
	if err != nil || o.Stdout != int64(len(out)) {
		t.Fatalf("%d %v", o.Stdout, err)
	}
	var st state
	if err := json.Unmarshal(o.State, &st); err != nil {
		t.Fatal(err)
	}
	return o.Observations, st
}

// traceLine is one stdout line of a trace: where it starts and ends, and its fields.
type traceLine struct {
	start, end int64
	f          fields
}

// lines finds a trace's lines holding all of the given fragments, in order.
func lines(out []byte, fragments ...string) []traceLine {
	var found []traceLine
	start := 0
	for _, l := range bytes.SplitAfter(out, []byte("\n")) {
		match := len(l) > 0
		for _, s := range fragments {
			match = match && bytes.Contains(l, []byte(s))
		}
		if match {
			var f fields
			json.Unmarshal(l, &f)
			found = append(found, traceLine{int64(start), int64(start + len(l)), f})
		}
		start += len(l)
	}
	return found
}

func obs(end int64, ordinal int, kind, turn, correlation, payload string) Observation {
	return Observation{End: end, Ordinal: ordinal, Kind: kind, Turn: turn, Correlation: correlation, Payload: json.RawMessage(payload)}
}

const success = `{"error":false,"stop":"end_turn","subtype":"success","terminal":"completed"}`

// turnFacts keeps the observations about turns, sessions and their listed prompts.
func turnFacts(obs []Observation) []Observation {
	var out []Observation
	for _, o := range obs {
		if o.Kind == "turn" || o.Kind == "session" || o.Kind == "result" || o.Kind == "startup" || o.Kind == "orphan" ||
			o.Kind == "listed" && string(o.Payload) == `{"list":"user_message_uuids"}` {
			out = append(out, o)
		}
	}
	return out
}

// TestTurns checks every fact, derived from the traces' own frames: each turn
// opens at the first started prompt, takes its session and listed prompts
// from its init, and closes at its result.
func TestTurns(t *testing.T) {
	for _, c := range []struct {
		name    string
		results []string
	}{
		// Prompts sent during streamed text start together as one new turn, both listed.
		{"merge", []string{success, success}},
		// An interrupted turn ends with its error result; the queued prompt opens the next.
		{"interrupt-queued", []string{`{"error":true,"stop":"","subtype":"error_during_execution","terminal":"aborted_streaming"}`, success}},
		// A prompt sent while a tool runs joins that turn: one turn, one result.
		{"busy-tool", []string{success}},
	} {
		out := trace(t, c.name)
		started, inits, results := lines(out, `"state":"started"`), lines(out, `"subtype":"init"`), lines(out, `"type":"result"`)
		var want []Observation
		next := 0
		for i, init := range inits {
			opener := started[next].f.str("command_uuid")
			want = append(want, obs(started[next].end, 0, "turn", opener, "", `{"by":"started"}`),
				obs(init.end, 0, "session", opener, init.f.str("session_id"), `{"own":true}`))
			for j, id := range init.f.strs("user_message_uuids") {
				want = append(want, obs(init.end, j+1, "listed", opener, id, `{"list":"user_message_uuids"}`))
			}
			want = append(want, obs(results[i].end, 0, "result", opener, "", c.results[i]))
			for next < len(started) && started[next].start < results[i].end {
				next++
			}
		}
		got, st := decodeAs(t, out)
		if got := turnFacts(got); !reflect.DeepEqual(got, want) || st.Turn != nil || !st.Opened {
			t.Errorf("%s:\n got %v\nwant %v", c.name, got, want)
		}
	}
	// A lone error result before any turn is a startup failure, never a turn.
	got, st := decodeAs(t, trace(t, "missing-session"))
	got = turnFacts(got)
	if want := []Observation{obs(801, 0, "startup", "", "", `{"error":true,"stop":"","subtype":"error_during_execution","terminal":""}`)}; !reflect.DeepEqual(got, want) || st.Opened {
		t.Errorf("missing session: %v", got)
	}
	// A result with no open turn after one has opened is an orphan: shown, changing no turn.
	out := append(trace(t, "busy-tool"), `{"type":"result","subtype":"success","is_error":true}`+"\n"...)
	got, st = decodeAs(t, out)
	if want := obs(int64(len(out)), 0, "orphan", "", "", `{"error":true,"stop":"","subtype":"success","terminal":""}`); !reflect.DeepEqual(got[len(got)-1], want) || st.Turn != nil {
		t.Errorf("orphan: %+v %+v", got[len(got)-1], st.turnState)
	}
}

// The state saved right after a turn's opening and init frames.
func TestSavedTurn(t *testing.T) {
	out := trace(t, "burst")
	started, init := lines(out, `"state":"started"`)[0], lines(out, `"subtype":"init"`)[0]
	key := started.f.str("command_uuid")
	for cut, init := range map[int64]bool{init.start: false, init.end: true} {
		o, _ := Decode(Input{Session: session, Stdout: out[:cut]})
		var st state
		json.Unmarshal(o.State, &st)
		if st.Turn == nil || st.Turn.Key != key || st.Turn.Start == nil || *st.Turn.Start != started.start || st.Turn.Init != init || !st.Opened {
			t.Errorf("after %d bytes: %+v, want %s from %d, init %v", cut, st.Turn, key, started.start, init)
		}
	}
}

// A turn with no prompt ID is keyed by where its opening frame starts, an
// input, so the same state after different bytes gives different keys.
func TestTurnWithoutID(t *testing.T) {
	out := trace(t, "background")
	at := lines(out, `"subtype":"init"`)[1].start
	got, _ := decodeAs(t, out)
	opened := got[len(got)-3]
	if want := obs(lines(out, `"subtype":"init"`)[1].end, 0, "turn", fmt.Sprintf("at:%d", at), "", `{"by":"init"}`); !reflect.DeepEqual(opened, want) {
		t.Fatalf("background turn: %+v, want %+v", opened, want)
	}
	extra := []byte(`{"type":"stream_event","event":{"type":"ping"}}` + "\n")
	moved := slices.Concat(out[:at], extra, out[at:])
	got, _ = decodeAs(t, moved)
	if key := got[len(got)-3].Turn; key != fmt.Sprintf("at:%d", int(at)+len(extra)) {
		t.Errorf("after one more frame the key is %s", key)
	}
}

// IDs are checked as the CLI wrote them, never shortened first, and every
// valid listed ID is kept, in order, with its ordinal.
func TestListedIDs(t *testing.T) {
	good := LineID("b-0123456789abcdef", "device:d-1", "k-1")
	other := LineID("b-0123456789abcdef", "device:d-1", "k-2")
	init := func(ids ...string) string {
		b, _ := json.Marshal(ids)
		return `{"type":"system","subtype":"init","session_id":"` + session + `","user_message_uuids":` + string(b) + `}`
	}
	o, _ := Decode(Input{Checkpoint: Checkpoint{Stdout: 7}, Session: session, Stdout: frames(init(good+"-bad", "", other))})
	end := int64(7 + len(init(good+"-bad", "", other)) + 1)
	want := []Observation{obs(end, 0, "turn", "at:7", "", `{"by":"init"}`), obs(end, 1, "session", "at:7", session, `{"own":true}`),
		obs(end, 2, "listed", "at:7", other, `{"list":"user_message_uuids"}`)}
	if !reflect.DeepEqual(o.Observations, want) {
		t.Errorf("a damaged first ID:\n got %v\nwant %v", o.Observations, want)
	}
	// A valid first entry keys the turn, which its result closes after a restart.
	frame := init(good, other)
	o, _ = Decode(Input{Checkpoint: Checkpoint{Stdout: 7}, Session: session, Stdout: frames(frame)})
	end = int64(7 + len(frame) + 1)
	want = []Observation{obs(end, 0, "turn", good, "", `{"by":"init"}`), obs(end, 1, "session", good, session, `{"own":true}`),
		obs(end, 2, "listed", good, good, `{"list":"user_message_uuids"}`), obs(end, 3, "listed", good, other, `{"list":"user_message_uuids"}`)}
	if !reflect.DeepEqual(o.Observations, want) {
		t.Errorf("a valid first ID:\n got %v\nwant %v", o.Observations, want)
	}
	o, _ = Decode(Input{Checkpoint: Checkpoint{Stdout: end, Version: o.Version, State: o.State}, Stdout: frames(`{"type":"result"}`)})
	if len(o.Observations) != 1 || o.Observations[0].Kind != "result" || o.Observations[0].Turn != good {
		t.Errorf("its result after a restart: %+v", o.Observations)
	}
	// A first entry of another type gives no key either, and later valid entries stay listed.
	for _, first := range []string{`7`, `{}`, `true`, `null`} {
		frame := `{"type":"system","subtype":"init","session_id":"` + session + `","user_message_uuids":[` + first + `,"` + other + `"]}`
		o, _ := Decode(Input{Checkpoint: Checkpoint{Stdout: 7}, Session: session, Stdout: frames(frame)})
		end := int64(7 + len(frame) + 1)
		want := []Observation{obs(end, 0, "turn", "at:7", "", `{"by":"init"}`), obs(end, 1, "session", "at:7", session, `{"own":true}`),
			obs(end, 2, "listed", "at:7", other, `{"list":"user_message_uuids"}`)}
		if !reflect.DeepEqual(o.Observations, want) {
			t.Errorf("first entry %s: %v", first, o.Observations)
		}
	}
	// Nor does an empty list, or a list that isn't one.
	for _, list := range []string{`[]`, `"` + good + `"`, `{"0":"` + good + `"}`} {
		frame := `{"type":"system","subtype":"init","session_id":"` + session + `","user_message_uuids":` + list + `}`
		o, _ := Decode(Input{Checkpoint: Checkpoint{Stdout: 7}, Session: session, Stdout: frames(frame)})
		if len(o.Observations) != 2 || o.Observations[0].Turn != "at:7" {
			t.Errorf("list %s: %v", list, o.Observations)
		}
	}
	o, _ = Decode(Input{Session: session, Stdout: frames(`{"type":"command_lifecycle","command_uuid":"` + good + `x","state":"started"}`)})
	if o.Observations[0].Turn != "at:0" {
		t.Errorf("a damaged started ID: %+v", o.Observations[0])
	}
	var many []string
	for i := range 1025 {
		many = append(many, LineID("b", "s", fmt.Sprint(i)))
	}
	o, _ = Decode(Input{Session: session, Stdout: frames(init(many...))})
	if n := len(o.Observations); n != 2+1025 || o.Observations[n-1].Correlation != many[1024] || o.Observations[n-1].Ordinal != n-1 {
		t.Errorf("1,025 listed IDs gave %d observations", n)
	}
}

// A session move is the first slice's refused effect: the reset, and the
// init naming another session, however their other fields look.
func TestSessionMoves(t *testing.T) {
	for _, name := range []string{"clear-plan", "clear-tool", "clear-text"} {
		out := trace(t, name)
		reset, init := lines(out, `"type":"conversation_reset"`)[0], lines(out, `"subtype":"init"`)
		var moved traceLine
		for _, l := range init {
			if l.start > reset.start {
				moved = l
				break
			}
		}
		got, _ := decodeAs(t, out)
		var refused []string
		for _, o := range got {
			if code, ok := Suspends(o); ok {
				refused = append(refused, fmt.Sprintf("%d %s %s", o.End, o.Kind, code))
			}
		}
		if len(refused) < 2 || refused[0] != fmt.Sprintf("%d reset reset", reset.end) || refused[1] != fmt.Sprintf("%d session session_change", moved.end) {
			t.Errorf("%s: %q", name, refused)
		}
	}
	for name, frame := range map[string]string{
		"reset":           `{"type":"conversation_reset","state":{"value":1},"trigger":[],"user_message_uuid":7}`,
		"another session": `{"type":"system","subtype":"init","state":{"value":1},"capabilities":"x","session_id":"` + LineID("a", "b", "c") + `"}`,
		"a broken ID":     `{"type":"system","subtype":"init","session_id":{"id":1}}`,
	} {
		o, _ := Decode(Input{Session: session, Stdout: frames(frame)})
		var codes []string
		for _, x := range o.Observations {
			if code, ok := Suspends(x); ok {
				codes = append(codes, code)
			}
		}
		if want := map[bool]string{true: "reset", false: "session_change"}[name == "reset"]; !slices.Equal(codes, []string{want}) {
			t.Errorf("%s: %q %v", name, codes, o.Observations)
		}
	}
	o, _ := Decode(Input{Session: session, Stdout: frames(`{"type":"system","subtype":"init","session_id":"` + session + `"}`)})
	if _, ok := Suspends(o.Observations[1]); ok {
		t.Error("the job's own session was refused")
	}
}

func TestAdvertisement(t *testing.T) {
	init := func(model string, flags ...string) string {
		b, _ := json.Marshal(flags)
		return `{"type":"system","subtype":"init","session_id":"` + session + `","model":"` + model + `","capabilities":` + string(b) + `}`
	}
	advertOf := func(o Output) *advert {
		var st state
		json.Unmarshal(o.State, &st)
		return st.Init
	}
	// The whole list is scanned for the supported flags, which keep their exact names.
	var list []string
	for i := range 64 {
		list = append(list, strings.Repeat("&", 64)+fmt.Sprint(i))
	}
	o, _ := Decode(Input{Session: session, Stdout: frames(init("m", append(list, FlagCancelQueued, FlagLifecycle)...))})
	if a := advertOf(o); !reflect.DeepEqual(a, &advert{Flags: []string{FlagLifecycle, FlagCancelQueued}, Model: "m"}) || len(o.State) > 1024 {
		t.Errorf("flag 65: %+v, state %d bytes", a, len(o.State))
	}
	// The latest init replaces the last: a flag it doesn't list is gone.
	first := o.Stdout
	o, _ = Decode(Input{Checkpoint: Checkpoint{Stdout: first, Version: o.Version, State: o.State}, Stdout: frames(`{"type":"result"}`, init("m", FlagCancelQueued))})
	if a := advertOf(o); !slices.Equal(a.Flags, []string{FlagCancelQueued}) {
		t.Errorf("after losing a flag: %q", a.Flags)
	}
	// Over 16 KiB, an init or a mode change is a fault ending the call, and the last advertisement stays.
	// A session move outranks it: the guard needs session_change, not the bound's fault.
	huge := strings.Repeat("m", maxAdvert)
	withSession := func(id string) string {
		return strings.Replace(init(huge), `"session_id":"`+session+`"`, `"session_id":"`+id+`"`, 1)
	}
	status := func(mode string) string {
		return `{"type":"system","subtype":"status","permissionMode":"` + mode + `"}`
	}
	for frame, code := range map[string]string{init(huge): "advertisement", status(strings.Repeat("p", maxAdvert)): "advertisement",
		withSession(LineID("a", "b", "c")): "session_change", withSession("x"): "session_change"} {
		c := Checkpoint{Stdout: first + o.Stdout, Version: o.Version, State: o.State}
		big, _ := Decode(Input{Checkpoint: c, Stdout: frames(frame, `{"type":"stream_event"}`)})
		var codes []string
		for _, x := range big.Observations {
			if got, ok := Suspends(x); ok {
				codes = append(codes, got)
			}
		}
		if !slices.Equal(codes, []string{code}) || big.Stdout != int64(len(frame)+1) || len(big.Live) != 0 ||
			!reflect.DeepEqual(advertOf(big), advertOf(o)) {
			t.Errorf("over its bound, want %s: %q %d %+v", code, codes, big.Stdout, advertOf(big))
		}
	}
	// The refused session keeps its ID, for the guard to see which session moved.
	foreign := LineID("a", "b", "c")
	big, _ := Decode(Input{Checkpoint: Checkpoint{Stdout: first + o.Stdout, Version: o.Version, State: o.State}, Stdout: frames(withSession(foreign))})
	if want := obs(first+o.Stdout+int64(len(withSession(foreign))+1), 0, "session", at(first+18), foreign, `{"own":false}`); !reflect.DeepEqual(big.Observations, []Observation{want}) {
		t.Errorf("an oversized move to another session: %+v, want %+v", big.Observations, want)
	}
	// Before the first system/init a mode is bounded too, and still nothing is advertised.
	started := `{"type":"command_lifecycle","command_uuid":"` + session + `","state":"started"}`
	for mode, fits := range map[string]bool{"plan": true, strings.Repeat("p", maxAdvert-11): true, strings.Repeat("p", maxAdvert-10): false} {
		m, _ := Decode(Input{Session: session, Stdout: frames(started, status(mode), `{"type":"stream_event"}`)})
		end := int64(len(started) + 1 + len(status(mode)) + 1)
		want := obs(end, 0, "mode", session, "", `{"mode":"`+mode+`"}`)
		if !fits {
			want = obs(end, 0, "fault", "", "", fmt.Sprintf(`{"code":"advertisement","start":%d}`, len(started)+1))
		}
		last := m.Observations[len(m.Observations)-1]
		all, _ := json.Marshal(last)
		if len(m.Observations) != 3 || !reflect.DeepEqual(last, want) || advertOf(m) != nil || len(all) > maxPayload || (len(m.Live) == 1) != fits {
			t.Errorf("a %d-byte mode before init: %+v, %d live", len(mode), last, len(m.Live))
		}
	}
	// Before a process's first system/init it advertises nothing; status frames report modes.
	o, _ = Decode(Input{Session: session, Stdout: trace(t, "burst")[:lines(trace(t, "burst"), `"subtype":"init"`)[0].start]})
	if advertOf(o) != nil {
		t.Errorf("before init: %+v", advertOf(o))
	}
	_, st := decodeAs(t, trace(t, "stop-cancel"))
	if !reflect.DeepEqual(st.Init, &advert{Flags: []string{FlagLifecycle, FlagCancelQueued}, Model: "model-x", Mode: ModeNoAsk, Version: "2.1.332"}) {
		t.Errorf("advertisement: %+v", st.Init)
	}
	got, st := decodeAs(t, trace(t, "clear-plan"))
	var modes []string
	for _, o := range got {
		if o.Kind == "mode" {
			modes = append(modes, string(o.Payload))
		}
	}
	if !slices.Equal(modes, []string{`{"mode":"plan"}`, `{"mode":"bypassPermissions"}`}) || st.Init.Mode != ModeNoAsk {
		t.Errorf("modes %q, last %q", modes, st.Init.Mode)
	}
}

// A saved state whose turn or advertisement breaks its rules is unusable.
func TestTurnStateChecks(t *testing.T) {
	for _, turn := range []string{`"turn":{}`, `"turn":{"key":"at:5","start":5}`, `"opened":true,"turn":{"key":"at:5","start":6}`,
		`"opened":true,"turn":{"key":"x","start":5}`, `"opened":true,"turn":{"key":"at:-1","start":-1}`,
		`"init":{"flags":["other"]}`, `"init":{"model":"` + strings.Repeat("m", maxAdvert) + `"}`} {
		c := Checkpoint{Stdout: 9, Version: 1, State: []byte(`{"session":"` + session + `",` + turn + `}`)}
		o, err := Decode(Input{Checkpoint: c, Stdout: frames(`{"type":"result"}`)})
		if err != nil || o.Stdout != 0 || len(o.Observations) != 0 || !reflect.DeepEqual(o.Faults, []Fault{{"stdout", 9, "state"}}) {
			t.Errorf("%s: %+v %v", turn, o, err)
		}
	}
	// A turn's start is always saved, zero included, and an advertisement implies an opened turn.
	for state, valid := range map[string]bool{`"opened":true,"turn":{"key":"` + session + `"}`: false,
		`"opened":true,"turn":{"key":"` + session + `","start":0}`: true, `"init":{"model":"m"}`: false, `"opened":true,"init":{"model":"m"}`: true} {
		c := Checkpoint{Stdout: 9, Version: 1, State: []byte(`{"session":"` + session + `",` + state + `}`)}
		o, _ := Decode(Input{Checkpoint: c, Stdout: frames(`{"type":"result"}`)})
		if (o.Stdout == 18) != valid || !valid && !reflect.DeepEqual(o.Faults, []Fault{{"stdout", 9, "state"}}) {
			t.Errorf("%s: %+v", state, o)
		}
	}
	// The turn's opening frame comes before the saved position, never at or after it.
	saved := []byte(`{"session":"` + session + `","opened":true,"turn":{"key":"at:5","start":5}}`)
	for stdout, valid := range map[int64]bool{20: true, 6: true, 5: false, 3: false} {
		o, _ := Decode(Input{Checkpoint: Checkpoint{Stdout: stdout, Version: 1, State: saved}, Stdout: frames(`{"type":"result"}`)})
		if got := len(o.Observations) == 1 && o.Observations[0].Turn == "at:5"; got != valid || !valid && !reflect.DeepEqual(o.Faults, []Fault{{"stdout", stdout, "state"}}) {
			t.Errorf("a turn opened at 5, saved at %d: %+v %+v", stdout, o.Observations, o.Faults)
		}
	}
}

// A result's error flag is a boolean or absent; anything else is a fault that
// ends the call and leaves the turn open.
func TestResultFlag(t *testing.T) {
	open := `{"type":"command_lifecycle","command_uuid":"` + session + `","state":"started"}`
	for flag, want := range map[string]string{`,"is_error":true`: `true`, `,"is_error":false`: `false`, ``: `false`,
		`,"is_error":"true"`: "", `,"is_error":1`: "", `,"is_error":{}`: "", `,"is_error":null`: ""} {
		for _, lead := range []string{open, ""} {
			result := `{"type":"result","subtype":"error_during_execution"` + flag + `}`
			out := frames(result, `{"type":"stream_event"}`)
			if lead != "" {
				out = frames(lead, result, `{"type":"stream_event"}`)
			}
			o, _ := Decode(Input{Session: session, Stdout: out})
			var st state
			json.Unmarshal(o.State, &st)
			last := o.Observations[len(o.Observations)-1]
			code, _ := Suspends(last)
			switch {
			case want == "" && (code != "malformed" || len(o.Live) != 0 || lead != "" && st.Turn == nil || lead == "" && st.Opened):
				t.Errorf("flag %q after %q: %+v, turn %+v", flag, lead, last, st.Turn)
			case want != "" && (!strings.Contains(string(last.Payload), `"error":`+want+`,`) || st.Turn != nil || len(o.Live) != 2 ||
				last.Kind != map[bool]string{true: "result", false: "startup"}[lead != ""]):
				t.Errorf("flag %q after %q: %+v", flag, lead, last)
			}
		}
	}
}

// The mode goes back with an Interrupt only while a plan waits, and only to the
// one that the process began in and left for plan mode.
func TestLeftForPlan(t *testing.T) {
	init := func(mode string) string {
		return `{"type":"system","subtype":"init","session_id":"` + session + `","permissionMode":"` + mode + `"}`
	}
	status := func(mode string) string {
		return `{"type":"system","subtype":"status","permissionMode":"` + mode + `"}`
	}
	asks := func(tool string) string {
		return `{"type":"control_request","request_id":"` + LineID("q", "q", tool) + `","request":{"subtype":"can_use_tool","tool_name":"` + tool +
			`","tool_use_id":"toolu_1","input":{},"requires_user_interaction":true}}`
	}
	withdrawn := `{"type":"control_cancel_request","request_id":"` + LineID("q", "q", exitPlan) + `"}`
	result := `{"type":"result","subtype":"success","is_error":false}`
	plan, question := asks(exitPlan), asks("AskUserQuestion")
	for name, c := range map[string]struct {
		frames []string
		want   string
	}{
		"a plan waits":                   {[]string{init(ModeNoAsk), status("plan"), plan}, ModeNoAsk},
		"in a later turn":                {[]string{init(ModeNoAsk), status("plan"), result, init("plan"), plan}, ModeNoAsk},
		"only an init says so":           {[]string{init(ModeNoAsk), result, init("plan"), plan}, ModeNoAsk},
		"it began in another mode":       {[]string{init("default"), status("plan"), plan}, "default"},
		"beside a question":              {[]string{init(ModeNoAsk), status("plan"), question, plan}, ModeNoAsk},
		"withdrawn":                      {[]string{init(ModeNoAsk), status("plan"), plan, withdrawn}, ""},
		"no plan waits":                  {[]string{init(ModeNoAsk), status("plan")}, ""},
		"only a question":                {[]string{init(ModeNoAsk), status("plan"), question}, ""},
		"it began in plan mode":          {[]string{init("plan"), plan}, ""},
		"it went back there":             {[]string{init("plan"), status("default"), status("plan"), plan}, ""},
		"plan mode before the first":     {[]string{status("plan"), init("plan"), plan}, ""},
		"it left plan mode":              {[]string{init(ModeNoAsk), status("plan"), status(ModeNoAsk), plan}, ""},
		"from a mode it didn't begin in": {[]string{init("default"), status(ModeNoAsk), status("plan"), plan}, ""},
		"no mode at first":               {[]string{init(""), status("plan"), plan}, ""},
		"a mode too long to keep":        {[]string{init(strings.Repeat("m", maxMode+1)), status("plan"), plan}, ""},
	} {
		whole, err := Decode(Input{Session: session, Stdout: frames(c.frames...)})
		if err != nil || len(whole.Faults) > 0 {
			t.Fatal(name, err, whole.Faults)
		}
		if got := LeftForPlan(whole.State); got != c.want {
			t.Errorf("%s: %q, want %q in %s", name, got, c.want, whole.State)
		}
		// The same with a save after each frame.
		at := Input{Session: session}
		for _, f := range c.frames {
			at.Stdout = frames(f)
			o, err := Decode(at)
			if err != nil || len(o.Faults) > 0 {
				t.Fatal(name, err, o.Faults)
			}
			at.Checkpoint = Checkpoint{Stdout: at.Checkpoint.Stdout + o.Stdout, Version: o.Version, State: o.State}
		}
		if got := LeftForPlan(at.State); got != c.want {
			t.Errorf("%s, frame by frame: %q, want %q in %s", name, got, c.want, at.State)
		}
	}
	// An earlier hub's state doesn't have the mode that the process began in.
	o, _ := Decode(Input{Session: session, Stdout: frames(init(ModeNoAsk))})
	old := Checkpoint{Stdout: o.Stdout, Version: o.Version, State: []byte(strings.Replace(string(o.State), `,"began":"`+ModeNoAsk+`"`, "", 1))}
	if string(old.State) == string(o.State) {
		t.Fatalf("no mode in %s", o.State)
	}
	o, _ = Decode(Input{Checkpoint: old, Session: session, Stdout: frames(status("plan"), plan)})
	if got := LeftForPlan(o.State); got != "" || len(o.Faults) > 0 {
		t.Errorf("an earlier hub's: %q, %v", got, o.Faults)
	}
}
