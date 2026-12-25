package claude

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
)

const mib = 1 << 20

// checkpoint decodes frames from the start: the snapshot of a process that
// wrote them, with any open turn's key.
func checkpoint(t *testing.T, frameLines ...string) (Checkpoint, string) {
	t.Helper()
	o, err := Decode(Input{Session: session, Stdout: frames(frameLines...)})
	var s state
	if err != nil || len(o.Faults) > 0 || o.Stdout != int64(len(frames(frameLines...))) || json.Unmarshal(o.State, &s) != nil {
		t.Fatalf("%v %+v", err, o.Faults)
	}
	return Checkpoint{Stdout: o.Stdout, Version: o.Version, State: o.State}, (&decoder{state: s}).turnKey()
}

func initFrame(flags ...string) string {
	return `{"type":"system","subtype":"init","session_id":"` + session + `","capabilities":["` + strings.Join(flags, `","`) + `"]}`
}

const result = `{"type":"result","subtype":"success","is_error":false}`

func started(id string) string {
	return `{"type":"command_lifecycle","command_uuid":"` + id + `","state":"started","session_id":"` + session + `"}`
}

// fact is an event as the decoder reports it: a receipt in state, a listed
// entry of list, as Decode writes its payload.
func fact(t *testing.T, kind, value string, closed bool) PromptEvent {
	t.Helper()
	id := LineID("b", "s", "fact")
	frame := map[string]string{
		"receipt":            `{"type":"command_lifecycle","command_uuid":"` + id + `","state":"` + value + `","session_id":"` + session + `"}`,
		"user_message_uuids": `{"type":"system","subtype":"init","session_id":"` + session + `","user_message_uuids":["` + id + `"]}`,
		"cancelled":          `{"type":"control_response","response":{"subtype":"success","request_id":"r","response":{"cancelled":["` + id + `"]}}}`,
		"still_queued":       `{"type":"control_response","response":{"subtype":"success","request_id":"r","response":{"still_queued":["` + id + `"]}}}`,
	}[map[bool]string{true: value, false: "receipt"}[kind == "listed"]]
	o, _ := Decode(Input{Session: session, Stdout: frames(frame)})
	for _, x := range o.Observations {
		if x.Kind == kind && x.Correlation == id {
			return PromptEvent{Kind: kind, Turn: x.Turn, Version: PayloadVersion, Payload: x.Payload, Result: closed}
		}
	}
	t.Fatalf("no %s %s", kind, value)
	return PromptEvent{}
}

func held(name string, size int, events ...PromptEvent) WrittenPrompt {
	return WrittenPrompt{LineID: LineID("b", "s", name), LineBytes: size, Events: events}
}

func judge4b(t *testing.T, cp Checkpoint, turn string, candidate int, written ...WrittenPrompt) (bool, error) {
	t.Helper()
	return Eligible(Queue{Checkpoint: cp, Session: session, Turn: turn, CandidateBytes: candidate, Written: written})
}

// Each gate on its own.
func TestEligibleGates(t *testing.T) {
	queued := fact(t, "receipt", "queued", false)
	var none Checkpoint
	idleLifecycle, _ := checkpoint(t, initFrame(FlagLifecycle), result)
	idlePlain, _ := checkpoint(t, initFrame(), result)
	idleCancelOnly, _ := checkpoint(t, initFrame(FlagCancelQueued), result)
	lost, _ := checkpoint(t, initFrame(FlagLifecycle), result, initFrame(), result)
	restored, _ := checkpoint(t, initFrame(FlagLifecycle), result, initFrame(), result, initFrame(FlagLifecycle), result)
	p := LineID("b", "s", "p")
	ownInit, ownKey := checkpoint(t, started(p), initFrame(FlagLifecycle))
	plainInit, plainKey := checkpoint(t, started(p), initFrame())
	cancelInit, cancelKey := checkpoint(t, started(p), initFrame(FlagCancelQueued))
	previous, previousKey := checkpoint(t, initFrame(FlagLifecycle), result, started(p))
	for name, c := range map[string]struct {
		cp      Checkpoint
		turn    string
		written []WrittenPrompt
		want    bool
	}{
		"idle and empty, before any init":                {none, "", nil, true},
		"idle and empty, no lifecycle":                   {idlePlain, "", nil, true},
		"an open turn alone, with its own init":          {ownInit, ownKey, nil, true},
		"an open turn alone, no lifecycle":               {plainInit, plainKey, nil, false},
		"an open turn alone, cancel_queued only":         {cancelInit, cancelKey, nil, false},
		"an open turn alone, a previous turn's init":     {previous, previousKey, nil, false},
		"outstanding alone, queued":                      {idleLifecycle, "", []WrittenPrompt{held("a", 1, queued)}, true},
		"outstanding alone, one not acknowledged":        {idleLifecycle, "", []WrittenPrompt{held("a", 1, queued), held("b", 1)}, false},
		"outstanding alone, before any init":             {none, "", []WrittenPrompt{held("a", 1, queued)}, false},
		"outstanding alone, no lifecycle":                {idlePlain, "", []WrittenPrompt{held("a", 1, queued)}, false},
		"outstanding alone, lifecycle lost":              {lost, "", []WrittenPrompt{held("a", 1, queued)}, false},
		"outstanding alone, lifecycle restored":          {restored, "", []WrittenPrompt{held("a", 1, queued)}, true},
		"outstanding alone, cancel_queued only":          {idleCancelOnly, "", []WrittenPrompt{held("a", 1, queued)}, false},
		"an open turn and outstanding, queued":           {ownInit, ownKey, []WrittenPrompt{held("a", 1, queued)}, true},
		"an open turn and outstanding, not acknowledged": {ownInit, ownKey, []WrittenPrompt{held("a", 1)}, false},
		// An isolated completed frees nothing and acknowledges nothing.
		"an isolated completed": {idleLifecycle, "", []WrittenPrompt{held("a", 1, fact(t, "receipt", "completed", false))}, false},
	} {
		if got, err := judge4b(t, c.cp, c.turn, 1, c.written...); err != nil || got != c.want {
			t.Errorf("%s: %t %v, want %t", name, got, err, c.want)
		}
	}
}

// A /clear goes only once nothing is under way or waits, and what follows it only once
// its own turn is over, whatever else runs by then.
func TestEligibleClears(t *testing.T) {
	queued, begun := fact(t, "receipt", "queued", false), fact(t, "receipt", "started", false)
	idle, _ := checkpoint(t, initFrame(FlagLifecycle), result)
	clear := LineID("b", "s", "clear")
	own, ownKey := checkpoint(t, started(clear), initFrame(FlagLifecycle))
	other, otherKey := checkpoint(t, started(LineID("b", "s", "other")), initFrame(FlagLifecycle))
	for name, c := range map[string]struct {
		cp              Checkpoint
		turn            string
		written         []WrittenPrompt
		clears, cleared bool
		want            bool
	}{
		"one when idle":                    {idle, "", nil, true, false, true},
		"one in a turn":                    {other, otherKey, nil, true, false, false},
		"one behind a message":             {idle, "", []WrittenPrompt{held("a", 1, queued)}, true, false, false},
		"one behind a message that ran":    {idle, "", []WrittenPrompt{held("a", 1, queued, begun)}, true, false, true},
		"one behind another that's over":   {idle, "", []WrittenPrompt{held("clear", 1, queued, begun)}, true, true, true},
		"behind one that waits":            {idle, "", []WrittenPrompt{held("clear", 1, queued)}, false, true, false},
		"behind one that waits for a turn": {other, otherKey, []WrittenPrompt{held("clear", 1, queued)}, false, true, false},
		"behind one in its turn":           {own, ownKey, []WrittenPrompt{held("clear", 1, queued, begun)}, false, true, false},
		"behind one that is over":          {idle, "", []WrittenPrompt{held("clear", 1, queued, begun)}, false, true, true},
		"behind one, in a later turn":      {other, otherKey, []WrittenPrompt{held("clear", 1, queued, begun)}, false, true, true},
		"behind one that was cancelled":    {other, otherKey, []WrittenPrompt{held("clear", 1, queued, fact(t, "receipt", "cancelled", false))}, false, true, true},
		"any other in the same turn":       {own, ownKey, []WrittenPrompt{held("clear", 1, queued, begun)}, false, false, true},
	} {
		got, err := Eligible(Queue{Checkpoint: c.cp, Session: session, Turn: c.turn, CandidateBytes: 1, Written: c.written, Clears: c.clears, Cleared: c.cleared})
		if err != nil || got != c.want {
			t.Errorf("%s: %t %v, want %t", name, got, err, c.want)
		}
	}
}

// Each line counts once until a fact releases it, whatever the facts' order
// or repetition; the sum, the candidate's included, may reach 16 MiB.
func TestEligibleMembership(t *testing.T) {
	idle, _ := checkpoint(t, initFrame(FlagLifecycle), result)
	ev := func(kind, value string) PromptEvent { return fact(t, kind, value, false) }
	queued := ev("receipt", "queued")
	for name, c := range map[string]struct {
		candidate int
		written   []WrittenPrompt
		want      bool
	}{
		"the candidate at 16 MiB":        {16 * mib, nil, true},
		"the candidate a byte over":      {16*mib + 1, nil, false},
		"a queued line, at 16 MiB":       {10 * mib, []WrittenPrompt{held("a", 6*mib, queued)}, true},
		"a queued line, a byte over":     {10*mib + 1, []WrittenPrompt{held("a", 6*mib, queued)}, false},
		"started":                        {10 * mib, []WrittenPrompt{held("a", 7*mib, queued, ev("receipt", "started"))}, true},
		"cancelled":                      {10 * mib, []WrittenPrompt{held("a", 7*mib, queued, ev("receipt", "cancelled"))}, true},
		"refused":                        {10 * mib, []WrittenPrompt{held("a", 7*mib, ev("receipt", "refused"))}, true},
		"discarded":                      {10 * mib, []WrittenPrompt{held("a", 7*mib, ev("receipt", "discarded"))}, true},
		"named cancelled":                {10 * mib, []WrittenPrompt{held("a", 7*mib, queued, ev("listed", "cancelled"))}, true},
		"named still queued":             {10 * mib, []WrittenPrompt{held("a", 7*mib, queued, ev("listed", "still_queued"))}, false},
		"still queued, not acknowledged": {1, []WrittenPrompt{held("a", 1, ev("listed", "still_queued"))}, false},
		"a start, then a late cancel": {10 * mib, []WrittenPrompt{held("a", 7*mib, queued, ev("receipt", "started"), ev("receipt", "cancelled"))},
			true},
		"a late queued after a start": {10 * mib, []WrittenPrompt{held("a", 7*mib, ev("receipt", "started"), queued)}, true},
		// Duplicate cancellations of one line return its space once: the other
		// line still counts.
		"cancelled twice, beside 7 MiB": {10 * mib, []WrittenPrompt{held("a", 5*mib, queued, ev("receipt", "cancelled"), ev("listed", "cancelled")),
			held("b", 7*mib, queued)}, false},
		"cancelled twice, beside 6 MiB": {10 * mib, []WrittenPrompt{held("a", 5*mib, queued, ev("receipt", "cancelled"), ev("receipt", "cancelled")),
			held("b", 6*mib, queued)}, true},
		// A settled line with no event yet still counts, and isn't acknowledged.
		"written, nothing seen": {1, []WrittenPrompt{held("a", 1)}, false},
		// All outstanding lines count together.
		"three at 16 MiB":        {7 * mib, []WrittenPrompt{held("a", 4*mib, queued), held("b", 5*mib, queued)}, true},
		"three, a byte over":     {7*mib + 1, []WrittenPrompt{held("a", 4*mib, queued), held("b", 5*mib, queued)}, false},
		"three, the first over":  {7 * mib, []WrittenPrompt{held("a", 4*mib+1, queued), held("b", 5*mib, queued)}, false},
		"all three acknowledged": {1, []WrittenPrompt{held("a", 1, queued), held("b", 1, queued), held("c", 1, queued)}, true},
		"the first not":          {1, []WrittenPrompt{held("a", 1), held("b", 1, queued), held("c", 1, queued)}, false},
		"the second not":         {1, []WrittenPrompt{held("a", 1, queued), held("b", 1), held("c", 1, queued)}, false},
		"the third not":          {1, []WrittenPrompt{held("a", 1, queued), held("b", 1, queued), held("c", 1)}, false},
		// A retired line's space returns once, however its release repeats.
		"cancelled twice, at 16 MiB": {9 * mib, []WrittenPrompt{held("a", 5*mib, queued, ev("receipt", "cancelled"), ev("receipt", "cancelled")),
			held("b", 7*mib, queued)}, true},
		"cancelled twice, a byte over": {9*mib + 1, []WrittenPrompt{held("a", 5*mib, queued, ev("receipt", "cancelled"), ev("receipt", "cancelled")),
			held("b", 7*mib, queued)}, false},
		"started, cancelled, at 16 MiB": {9 * mib, []WrittenPrompt{held("a", 5*mib, queued, ev("receipt", "started"), ev("receipt", "cancelled")),
			held("b", 7*mib, queued)}, true},
		"started, cancelled, a byte over": {9*mib + 1, []WrittenPrompt{held("a", 5*mib, queued, ev("receipt", "started"), ev("receipt", "cancelled")),
			held("b", 7*mib, queued)}, false},
		"started, named cancelled, a byte over": {9*mib + 1, []WrittenPrompt{held("a", 5*mib, queued, ev("receipt", "started"), ev("listed", "cancelled")),
			held("b", 7*mib, queued)}, false},
		// A later listing without its result doesn't undo a start.
		"started, then named unresolved": {9 * mib, []WrittenPrompt{held("a", 8*mib, queued, ev("receipt", "started"), fact(t, "listed", "user_message_uuids", false))}, true},
		// Lengths past any real line can't wrap the sum.
		"a line of the largest length":     {1, []WrittenPrompt{held("a", math.MaxInt, queued)}, false},
		"two lines summing past the limit": {1, []WrittenPrompt{held("a", math.MaxInt/2+1, queued), held("b", math.MaxInt/2+1, queued)}, false},
		"the largest candidate":            {math.MaxInt, nil, false},
		"the largest candidate, a line":    {math.MaxInt, []WrittenPrompt{held("a", math.MaxInt, queued)}, false},
	} {
		if got, err := judge4b(t, idle, "", c.candidate, c.written...); err != nil || got != c.want {
			t.Errorf("%s: %t %v, want %t", name, got, err, c.want)
		}
	}
	// 11 MiB, then 11 more: the second goes once the first has started.
	a := held("a", 11*mib, queued)
	if got, _ := judge4b(t, idle, "", 11*mib, a); got {
		t.Error("11 + 11 MiB went")
	}
	a.Events = append(a.Events, ev("receipt", "started"))
	if got, _ := judge4b(t, idle, "", 11*mib, a); !got {
		t.Error("11 MiB after the first started didn't go")
	}
}

// The serial fallback: an init naming a prompt, with that turn's result,
// releases it. Lists keep their own meanings, and a state or list the
// judgement doesn't know confers nothing.
func TestEligibleLists(t *testing.T) {
	idle, _ := checkpoint(t, initFrame(FlagLifecycle), result)
	queued := fact(t, "receipt", "queued", false)
	named := func(closed bool) PromptEvent { return fact(t, "listed", "user_message_uuids", closed) }
	for name, c := range map[string]struct {
		written []WrittenPrompt
		want    bool
	}{
		"two named, one result, a third omitted": {[]WrittenPrompt{held("a", 8*mib, queued, named(true)), held("b", 8*mib, queued, named(true)),
			held("c", 7*mib, queued)}, true},
		"the omitted third over the bound": {[]WrittenPrompt{held("a", 8*mib, queued, named(true)), held("b", 8*mib, queued, named(true)),
			held("c", 7*mib+1, queued)}, false},
		"named, no result yet":                {[]WrittenPrompt{held("a", 8*mib, queued, named(false))}, false},
		"named, then named with its result":   {[]WrittenPrompt{held("a", 8*mib, queued, named(false), named(true))}, true},
		"still queued, with a result":         {[]WrittenPrompt{held("a", 8*mib, queued, fact(t, "listed", "still_queued", true))}, false},
		"named, and still queued with result": {[]WrittenPrompt{held("a", 8*mib, queued, named(false), fact(t, "listed", "still_queued", true))}, false},
		"a receipt with a result":             {[]WrittenPrompt{held("a", 8*mib, fact(t, "receipt", "queued", true))}, false},
	} {
		if got, err := judge4b(t, idle, "", 9*mib, c.written...); err != nil || got != c.want {
			t.Errorf("%s: %t %v, want %t", name, got, err, c.want)
		}
	}
	// Missing, empty, mistyped or unknown states and lists acknowledge and
	// release nothing.
	// Each alone, with room to send: no acknowledgement; and beside a queued
	// receipt, past the bound unless freed: no release. Then a queued receipt
	// lets the head go.
	for _, c := range []struct{ kind, p string }{{"receipt", `{}`}, {"receipt", `{"state":""}`}, {"receipt", `{"state":7}`},
		{"receipt", `{"state":"Queued"}`}, {"receipt", `{"state":"cancelled "}`}, {"receipt", `{"list":"cancelled"}`},
		{"listed", `{}`}, {"listed", `{"list":""}`}, {"listed", `{"list":7}`}, {"listed", `{"list":"stopped"}`}, {"listed", `{"state":"queued"}`}} {
		e := PromptEvent{Kind: c.kind, Version: PayloadVersion, Payload: []byte(c.p), Result: true}
		if got, err := judge4b(t, idle, "", 1, held("a", 1, e)); err != nil || got {
			t.Errorf("%s %s alone: %t %v", c.kind, c.p, got, err)
		}
		if got, err := judge4b(t, idle, "", 9*mib, held("a", 8*mib, queued, e)); err != nil || got {
			t.Errorf("%s %s beside queued: %t %v", c.kind, c.p, got, err)
		}
		if got, err := judge4b(t, idle, "", 1, held("a", 1, e, queued)); err != nil || !got {
			t.Errorf("%s %s, then queued: %t %v", c.kind, c.p, got, err)
		}
	}
}

// A snapshot the judgement can't use is an error, not a hold.
func TestEligibleErrors(t *testing.T) {
	idle, _ := checkpoint(t, initFrame(FlagLifecycle), result)
	open, key := checkpoint(t, started(LineID("b", "s", "p")), initFrame(FlagLifecycle))
	ok := held("a", 1, fact(t, "receipt", "queued", false))
	with := func(e PromptEvent) WrittenPrompt { return held("a", 1, e) }
	for name, q := range map[string]Queue{
		"corrupt state":               {Checkpoint: Checkpoint{Stdout: 9, Version: 1, State: []byte("{")}, Session: session, CandidateBytes: 1},
		"another version":             {Checkpoint: Checkpoint{Stdout: idle.Stdout, Version: 2, State: idle.State}, Session: session, CandidateBytes: 1},
		"version zero, bytes":         {Checkpoint: Checkpoint{Version: 0, State: idle.State}, Session: session, CandidateBytes: 1},
		"a version, no bytes":         {Checkpoint: Checkpoint{Stdout: 9, Version: 1}, Session: session, CandidateBytes: 1},
		"a turn after its checkpoint": {Checkpoint: Checkpoint{Stdout: 0, Version: open.Version, State: open.State}, Session: session, Turn: key, CandidateBytes: 1},
		"another session":             {Checkpoint: idle, Session: LineID("b", "s", "other"), CandidateBytes: 1},
		"no session":                  {CandidateBytes: 1},
		"a turn the state lacks":      {Checkpoint: idle, Session: session, Turn: key, CandidateBytes: 1},
		"no turn, the state's open":   {Checkpoint: open, Session: session, CandidateBytes: 1},
		"another turn":                {Checkpoint: open, Session: session, Turn: "at:0", CandidateBytes: 1},
		"no candidate":                {Checkpoint: idle, Session: session},
		"a line of no bytes":          {Checkpoint: idle, Session: session, CandidateBytes: 1, Written: []WrittenPrompt{held("a", 0)}},
		"another payload version": {Checkpoint: idle, Session: session, CandidateBytes: 1,
			Written: []WrittenPrompt{with(PromptEvent{Kind: "receipt", Version: 2, Payload: ok.Events[0].Payload})}},
		"a payload not JSON": {Checkpoint: idle, Session: session, CandidateBytes: 1, Written: []WrittenPrompt{with(PromptEvent{Kind: "receipt", Version: 1, Payload: []byte("{")})}},
		"a null payload":     {Checkpoint: idle, Session: session, CandidateBytes: 1, Written: []WrittenPrompt{with(PromptEvent{Kind: "receipt", Version: 1, Payload: []byte("null")})}},
		"a list payload":     {Checkpoint: idle, Session: session, CandidateBytes: 1, Written: []WrittenPrompt{with(PromptEvent{Kind: "listed", Version: 1, Payload: []byte("[]")})}},
		"another kind":       {Checkpoint: idle, Session: session, CandidateBytes: 1, Written: []WrittenPrompt{with(PromptEvent{Kind: "result", Version: 1, Payload: []byte("{}")})}},
		"a negative stdout":  {Checkpoint: Checkpoint{Stdout: -1}, Session: session, CandidateBytes: 1},
		"a negative stderr":  {Checkpoint: Checkpoint{Stderr: -1}, Session: session, CandidateBytes: 1},
		// A later line's damage is found even when an earlier one already
		// decides the hold.
		"over the limit, then another version": {Checkpoint: idle, Session: session, CandidateBytes: 1,
			Written: []WrittenPrompt{held("a", math.MaxInt, ok.Events...), held("b", 1, PromptEvent{Kind: "receipt", Version: 2, Payload: ok.Events[0].Payload})}},
		"unacknowledged, then a null payload": {Checkpoint: idle, Session: session, CandidateBytes: 1,
			Written: []WrittenPrompt{held("a", 1), held("b", 1, PromptEvent{Kind: "receipt", Version: 1, Payload: []byte("null")})}},
		"another version after a release": {Checkpoint: idle, Session: session, CandidateBytes: 1,
			Written: []WrittenPrompt{held("a", 1, fact(t, "receipt", "started", false), PromptEvent{Kind: "receipt", Version: 2, Payload: ok.Events[0].Payload})}},
	} {
		if got, err := Eligible(q); !errors.Is(err, ErrQueue) || got {
			t.Errorf("%s: %t %v", name, got, err)
		}
	}
}

// The same decision at every frame of real traces, whether the decoder ran
// through or restarted at each frame before it, built as the router builds
// the snapshot: each prompt written just before its first frame, receipts and
// listed entries per line, each listed entry's Result from a later result of
// its turn. Expected decisions are checked at the frames where they change.
// Without lifecycle, the trace loses its lifecycle frames and its init
// capabilities, so only the serial fallback frees space.
func TestEligibleRestarts(t *testing.T) {
	type probe struct{ frame, candidate int }
	for _, c := range []struct {
		name, trace string
		plain       bool // no lifecycle frames or capabilities
		only        int  // prompts written, in order; 0 for all
		omitted     bool // another line written first, never named
		candidate   int
		want        map[int]bool // decisions after these frames, numbered from 1
		probes      map[probe]bool
	}{
		{"merge", "merge", false, 0, false, 7 * mib,
			map[int]bool{1: true, 2: false, 3: false, 4: true, 11: true, 12: true, 23: true, 26: false, 28: true, 40: true},
			map[probe]bool{{12, 7*mib + 1}: false, {23, 7*mib + 1}: false, {28, 16 * mib}: true}},
		{"merge without lifecycle", "merge", true, 0, false, 3 * mib,
			map[int]bool{1: true, 2: false, 4: false, 23: false, 37: false, 38: true, 40: true}, nil},
		{"merge without lifecycle, A alone", "merge", true, 1, false, 3 * mib,
			map[int]bool{1: true, 2: false, 22: false, 23: true, 40: true}, nil},
		{"merge without lifecycle, an omitted line", "merge", true, 0, true, 3 * mib,
			map[int]bool{1: false, 23: false, 38: false, 40: false}, nil},
		{"interrupt-queued", "interrupt-queued", false, 0, false, 12 * mib,
			map[int]bool{4: true, 11: true, 20: true, 21: true, 22: false, 23: true, 34: true},
			map[probe]bool{{21, 12*mib + 1}: false, {11, 12*mib + 1}: false, {22, 16 * mib}: false}},
		{"stop-cancel", "stop-cancel", false, 0, false, 8 * mib,
			map[int]bool{4: true, 12: false, 13: true, 15: true, 22: true},
			map[probe]bool{{13, 12 * mib}: false, {14, 12 * mib}: true, {15, 12 * mib}: true}},
	} {
		raw := strings.Split(strings.TrimSuffix(string(trace(t, c.trace)), "\n"), "\n")
		var ids []string
		writeAt := map[string]int{}
		for k, l := range raw {
			var f fields
			json.Unmarshal([]byte(l), &f)
			named := f.strs("user_message_uuids")
			if f.str("type") == "command_lifecycle" {
				named = []string{f.str("command_uuid")}
			}
			for _, id := range named {
				if _, ok := writeAt[id]; !ok {
					ids, writeAt[id] = append(ids, id), k+1
				}
			}
		}
		if c.only > 0 {
			ids = ids[:c.only]
		}
		sid := lines(trace(t, c.trace), `"subtype":"init"`)[0].f.str("session_id") // the job's session, known from the start
		var stream []byte
		var chained []Observation
		var cp Checkpoint
		decide := func(frame, candidate int, obs []Observation, cp Checkpoint) (bool, error) {
			var s state
			json.Unmarshal(cp.State, &s)
			q := Queue{Checkpoint: cp, Session: sid, Turn: (&decoder{state: s}).turnKey(), CandidateBytes: candidate}
			if c.omitted {
				q.Written = append(q.Written, WrittenPrompt{LineID: LineID("b", "s", "omitted"), LineBytes: mib})
			}
			for i, id := range ids {
				if writeAt[id] > frame {
					continue
				}
				w := WrittenPrompt{LineID: id, LineBytes: (i + 3) * mib}
				for _, o := range obs {
					if (o.Kind == "receipt" || o.Kind == "listed") && o.Correlation == id {
						closed := o.Kind == "listed" && slices.ContainsFunc(obs, func(r Observation) bool { return r.Kind == "result" && r.Turn == o.Turn && r.End > o.End })
						w.Events = append(w.Events, PromptEvent{Kind: o.Kind, Turn: o.Turn, Version: PayloadVersion, Payload: o.Payload, Result: closed})
					}
				}
				q.Written = append(q.Written, w)
			}
			return Eligible(q)
		}
		for k, l := range raw {
			frame := k + 1
			var f map[string]any
			json.Unmarshal([]byte(l), &f)
			if c.plain && f["type"] == "command_lifecycle" {
				l = ""
			} else if c.plain && f["capabilities"] != nil {
				delete(f, "capabilities")
				b, _ := json.Marshal(f)
				l = string(b)
			}
			if l != "" {
				stream = append(stream, l+"\n"...)
				step, err := Decode(Input{Checkpoint: cp, Session: sid, Stdout: []byte(l + "\n")})
				if err != nil || len(step.Faults) > 0 || step.Stdout != int64(len(l)+1) {
					t.Fatalf("%s at %d: %v %+v, %d bytes", c.name, frame, err, step.Faults, step.Stdout)
				}
				chained, cp = append(chained, step.Observations...), Checkpoint{Stdout: cp.Stdout + step.Stdout, Version: step.Version, State: step.State}
			}
			whole, err := Decode(Input{Session: sid, Stdout: stream})
			if err != nil || len(whole.Faults) > 0 || whole.Stdout != int64(len(stream)) {
				t.Fatalf("%s through %d: %v %+v", c.name, frame, err, whole.Faults)
			}
			at := Checkpoint{Stdout: whole.Stdout, Version: whole.Version, State: whole.State}
			if len(stream) == 0 {
				at = Checkpoint{}
			}
			candidates := []int{c.candidate}
			for p := range c.probes {
				if p.frame == frame {
					candidates = append(candidates, p.candidate)
				}
			}
			for _, candidate := range candidates {
				through, errA := decide(frame, candidate, whole.Observations, at)
				restarted, errB := decide(frame, candidate, chained, cp)
				if through != restarted || errA != nil || errB != nil {
					t.Fatalf("%s at %d: through %t %v, restarted %t %v", c.name, frame, through, errA, restarted, errB)
				}
				want, ok := c.want[frame]
				if candidate != c.candidate {
					want, ok = c.probes[probe{frame, candidate}], true
				}
				if ok && through != want {
					t.Errorf("%s at frame %d, candidate %d: %t, want %t", c.name, frame, candidate, through, want)
				}
			}
		}
	}
}
