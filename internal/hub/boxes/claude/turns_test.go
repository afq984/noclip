package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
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
	in := Input{Session: f.SessionID, Stdout: out, StdoutEOF: true}
	var all []Observation
	for {
		o, err := Decode(in)
		all = append(all, o.Observations...)
		if err == nil && o.Moved != "" { // where it stops
			in.Checkpoint, in.Stdout = Checkpoint{Stdout: in.Checkpoint.Stdout + o.Stdout, Version: o.Version, State: o.State}, in.Stdout[o.Stdout:]
			continue
		}
		if err != nil || o.Stdout != int64(len(in.Stdout)) {
			t.Fatalf("%d %v", o.Stdout, err)
		}
		var st state
		if err := json.Unmarshal(o.State, &st); err != nil {
			t.Fatal(err)
		}
		return all, st
	}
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

// After a reported /clear the next init says which session goes on. Decoding stops
// there, as what follows is that session's, and its result is no turn to tell of.
func TestCleared(t *testing.T) {
	for _, name := range []string{"clear-plan", "clear-tool", "clear-text"} {
		out := trace(t, name)
		reset := lines(out, `"type":"conversation_reset"`)[0]
		inits := lines(out, `"subtype":"init"`)
		moving := inits[slices.IndexFunc(inits, func(l traceLine) bool { return l.start > reset.start })]
		from, to := reset.f.str("session_id"), moving.f.str("session_id")
		at, err := time.Parse(time.RFC3339, reset.f.str("timestamp"))
		if err != nil {
			t.Fatal(err)
		}
		o, err := DecodeRead(Input{Session: from, Stdout: out, StdoutEOF: true})
		if err != nil || o.Moved != to || o.Stdout != moving.end {
			t.Fatalf("%s: moved to %q at %d, want %q at %d: %v", name, o.Moved, o.Stdout, to, moving.end, err)
		}
		last := o.Live[len(o.Live)-1]
		if last.Type != NowIn || last.End != moving.end {
			t.Errorf("%s: %s at %d is live last", name, last.Type, last.End)
		}
		got, st := decodeAs(t, out)
		if st.Session != to || st.Cleared || st.ClearedAt != 0 {
			t.Errorf("%s: %+v", name, st)
		}
		var sessions []string
		for _, o := range got {
			if code, ok := Suspends(o); ok {
				t.Errorf("%s: %s refused, %s", name, o.Kind, code)
			}
			if o.Kind == "session" {
				sessions = append(sessions, o.Correlation+string(o.Payload))
			}
			if o.Kind == "result" && o.End > moving.end {
				if p := string(o.Payload); !strings.Contains(p, `"command":"clear"`) || !strings.Contains(p, `"empty":true`) {
					t.Errorf("%s: %s", name, o.Payload)
				}
				break
			}
		}
		if want := []string{from + `{"own":true}`, to + `{"at":` + fmt.Sprint(at.UnixMilli()) + `,"moved":true,"own":false}`}; !slices.Equal(sessions, want) {
			t.Errorf("%s: %q, want %q", name, sessions, want)
		}
	}
	const reset = `{"type":"conversation_reset","trigger":"clear"}`
	init := func(id string) string {
		return `{"type":"system","subtype":"init","session_id":"` + id + `"}`
	}
	other := LineID("a", "b", "c")
	for name, c := range map[string]struct {
		frames []string
		moved  string
		codes  string
	}{
		"saved between the two":     {[]string{reset, "", init(other)}, other, ""},
		"with a turn's end between": {[]string{reset, `{"type":"result"}`, init(other)}, other, ""},
		"but the same session":      {[]string{reset, init(session), init(other)}, "", "session_change"},
		"and a damaged one":         {[]string{reset, init("x")}, "", "unknown_session"},
		"twice":                     {[]string{reset, reset, init(other)}, other, ""},
		"then a reset of its own":   {[]string{reset, `{"type":"conversation_reset","trigger":"else"}`}, "", ""},
		"and too much to advertise": {[]string{reset, strings.Replace(init(other), `"}`, `","model":"`+strings.Repeat("m", maxAdvert)+`"}`, 1)}, "", "session_change"},
		"after a reset of its own":  {[]string{`{"type":"conversation_reset","trigger":"else"}`, init(other)}, "", "session_change"},
		"without the reset":         {[]string{init(other)}, "", "session_change"},
		"and nothing more yet":      {[]string{reset}, "", ""},
	} {
		in := Input{Session: session}
		var codes []string
		moved := ""
		for _, part := range strings.Split(strings.Join(c.frames, "\n")+"\n", "\n\n") {
			in.Stdout = []byte(strings.TrimSuffix(part, "\n") + "\n")
			o, err := DecodeRead(in)
			if err != nil {
				t.Fatal(name, err)
			}
			for _, x := range o.Observations {
				if code, ok := Suspends(x); ok {
					codes = append(codes, code)
				}
			}
			in.Checkpoint, moved = Checkpoint{Stdout: in.Checkpoint.Stdout + o.Stdout, Version: o.Version, State: o.State}, o.Moved
		}
		if moved != c.moved || strings.Join(codes, " ") != c.codes {
			t.Errorf("%s: moved to %q, refused %q", name, moved, codes)
		}
	}
	for text, want := range map[string]bool{"/clear": true, "/reset": true, "/new": true, "/clear My name": true, "/new\nmy name": true, "/clear ": true,
		" /clear": false, "/clearly": false, "/CLEAR": false, "clear": false, "/clear-all": false, "": false, "/newer": false, "Use /clear": false} {
		if Clears(text) != want {
			t.Errorf("%q clears: %v", text, !want)
		}
	}
}

// A session move that no /clear explains is refused: another reset, and an init
// naming another session, however their other fields look.
func TestSessionMoves(t *testing.T) {
	for name, frame := range map[string]string{
		"reset":           `{"type":"conversation_reset","new_conversation_id":"` + LineID("a", "b", "c") + `","state":{"value":1},"trigger":[],"user_message_uuid":7}`,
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
		if want := map[string]string{"reset": "reset", "another session": "session_change", "a broken ID": "unknown_session"}[name]; !slices.Equal(codes, []string{want}) {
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
		withSession(LineID("a", "b", "c")): "session_change", withSession("x"): "unknown_session"} {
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

// A result's error flag is a boolean or absent (including null); anything else is a fault that
// ends the call and leaves the turn open.
func TestResultFlag(t *testing.T) {
	open := `{"type":"command_lifecycle","command_uuid":"` + session + `","state":"started"}`
	for flag, want := range map[string]string{`,"is_error":true`: `true`, `,"is_error":false`: `false`, ``: `false`,
		`,"is_error":"true"`: "", `,"is_error":1`: "", `,"is_error":{}`: "", `,"is_error":null`: "false"} {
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

func TestOptionalFields(t *testing.T) {
	for _, raw := range []string{
		`{"type":"conversation_reset"}`,
		`{"type":"conversation_reset","trigger":"rewind"}`,
		`{"type":"conversation_reset","new_conversation_id":"` + session + `"}`,
		`{"type":"result","is_error":null}`,
		`{"type":"control_response","response":{"request_id":"a"}}`,
		`{"type":"control_response","response":{"subtype":"success"}}`,
	} {
		out, err := Decode(Input{Session: session, Stdout: frames(raw)})
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range out.Observations {
			if code, stop := Suspends(o); stop && code != "unmatched_reply" {
				t.Errorf("%s: %s", raw, code)
			}
		}
	}
}

// Both pinned versions report subtype success even on the stand-in's HTTP 401.
func TestLoginRejected(t *testing.T) {
	const rejected = `{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error","api_error_status":401}`
	for _, result := range []string{rejected, strings.Replace(rejected, "401", "403", 1), strings.Replace(rejected, "true", "false", 1), strings.Replace(rejected, "api_error", "interrupted", 1), `{"type":"result","is_error":true,"result":"Failed to authenticate. API Error: 401"}`} {
		events, _ := decodeAs(t, []byte(`{"type":"command_lifecycle","state":"started"}
{"type":"system","subtype":"api_retry","error_status":401,"error":"authentication_failed"}
`+result+"\n"))
		last := events[len(events)-1]
		if last.Kind != "result" || bytes.Contains(last.Payload, []byte(`"reason":"login_rejected"`)) != (result == rejected) {
			t.Errorf("%s gave %+v", result, events)
		}
	}
}
