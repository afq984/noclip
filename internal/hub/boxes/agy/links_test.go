package agy

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// What a turn began with is its first step or call. A step that was there before and an update may be
// an earlier turn's, and what this version can't read says nothing.
func TestBegan(t *testing.T) {
	const (
		text  = `agent_message_chunk "messageId":"step-7"`
		old   = `agent_message_chunk "messageId":"step-4"`
		think = `agent_thought_chunk "messageId":"step-5"`
		call  = `tool_call "toolCallId":"one","name":"run_command"`
		did   = `tool_call_update "toolCallId":"two","name":"run_command","status":"completed"`
		asked = `tool_call_update "toolCallId":"which","name":"ask_question","status":"completed"`
	)
	for want, frames := range map[Evidence][]string{
		{}:                                     {`user_message_chunk "messageId":"step-9"`, did, old, `agent_message_chunk "messageId":"7"`, `?agent_message_chunk "messageId":"step-9"`, `tool_call "toolCallId":"` + strings.Repeat("x", 257) + `"`},
		{Message: "step-7"}:                    {old, text, call, think},
		{Message: "step-5"}:                    {did, think, text},
		{Call: "one"}:                          {`tool_call_update "toolCallId":"which","name":"ask_question","status":"pending"`, call, text},
		{Message: "step-7", Answered: "which"}: {asked, text},
	} {
		var live []adapter.Live
		for _, f := range frames {
			kind, rest, _ := strings.Cut(f, " ")
			kind, unread := strings.CutPrefix(kind, "?")
			live = append(live, adapter.Live{Type: kind, Unrecognized: unread, Frame: []byte(`{"params":{"update":{"sessionUpdate":"` + kind + `",` + rest + `}}}`)})
		}
		if got := Began(live, 4); got != want {
			t.Errorf("%q began with %+v, not %+v", frames, got, want)
		}
	}
}

func TestResolve(t *testing.T) {
	s, db := database(t, "schema", "steps")
	line := id(1)
	want := sha256.Sum256([]byte(line))
	resolve := func(message, call string, idx int64) Link {
		t.Helper()
		l, err := s.Source().Resolve(t.Context(), line, message, call)
		if err != nil {
			t.Fatal(err)
		}
		if idx < 0 {
			if l != (Link{}) {
				t.Fatalf("spurious link: %+v", l)
			}
			return l
		}
		if l.Idx != idx || l.Line != line || l.Turn == "" || l.Key == "" {
			t.Fatal(l)
		}
		u := readStep(t, s, idx).decode(true)
		e := (&Reader{Links: map[int64]Link{idx: l}}).shown(u, l.Trajectory).Events[0]
		if e.User.From != nil || len(e.User.Sends) != 1 || e.User.Sends[0] != line || e.UID != fmt.Sprintf("%x:0", want[:8]) {
			t.Fatal(e)
		}
		return l
	}
	resolve("step-1", "", 0)
	resolve("step-5", "", 2)
	resolve("", "20000000-0000-4000-8000-000000000001", 2)
	resolve("", "wrong", -1)
	for _, message := range []string{"step-18", "step-0", "step-7", "step-01", "1", "step--1", "step-1099511627776", ""} {
		resolve(message, "", -1)
	}
	// A different user's identical words between prompt and reply. The
	// reply is on the far side of a whole page of unrelated steps.
	execSQL(t, db, "UPDATE steps SET idx=100 WHERE idx=1")
	execSQL(t, db, `WITH RECURSIVE n(i) AS (SELECT 26 UNION ALL SELECT i+1 FROM n WHERE i<99)
		INSERT INTO steps (idx) SELECT i FROM n`)
	l := resolve("step-100", "", 0)
	execSQL(t, db, "DELETE FROM steps WHERE idx=0; UPDATE steps SET idx=0 WHERE idx=2")
	e := (&Reader{Links: map[int64]Link{0: l}}).shown(readStep(t, s, 0).decode(true), l.Trajectory).Events[0]
	if e.User.From == nil || len(e.User.Sends) != 0 {
		t.Fatal("link survived replacement")
	}
	execSQL(t, db, "DELETE FROM steps")
	fixture(t, db, "overlap")
	resolve("step-1", "", -1)
	resolve("step-3", "", -1)
}

func TestAmbiguousAcrossBatches(t *testing.T) {
	s, db := database(t, "schema", "steps")
	execSQL(t, db, "UPDATE steps SET idx=5000 WHERE idx=1")
	check := func(linked bool) {
		t.Helper()
		l, err := s.Source().Resolve(t.Context(), id(3), "step-5000", "")
		if err != nil || linked != (l.Line == id(3)) {
			t.Fatal(l, err)
		}
	}
	check(true)
	execSQL(t, db, `INSERT INTO steps (idx,step_type,status,metadata,step_payload)
		SELECT 4999,step_type,status,metadata,step_payload FROM steps WHERE idx=0`)
	check(false)
}

func TestLocalEvidence(t *testing.T) {
	s, db := database(t, "schema", "steps")
	call := readStep(t, s, 4).decode(true).Events[0].Call.CallID
	execSQL(t, db, `INSERT INTO steps(idx,step_type,status,metadata,step_payload)
		SELECT 26,step_type,status,metadata,step_payload FROM steps WHERE idx=4`)
	if l, err := s.Source().Resolve(t.Context(), id(1), "", call); err != nil || l != (Link{}) {
		t.Fatal("ambiguous tool", l, err)
	}
	execSQL(t, db, "DELETE FROM steps WHERE idx=26")
	appendRows(t, db, 26, 2200)
	if l, err := s.Source().Resolve(t.Context(), id(1), "", call); err != nil || l != (Link{}) {
		t.Fatal("searched past the batch limit", l, err)
	}
	if l, err := s.Source().Resolve(t.Context(), id(1), "step-1", ""); err != nil || l.Line != id(1) {
		t.Fatal("missed numbered output", l, err)
	}
}
