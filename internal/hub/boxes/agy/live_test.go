package agy

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

func chunk(message, text string, thought bool) adapter.Live {
	kind := "agent_message_chunk"
	if thought {
		kind = "agent_thought_chunk"
	}
	b, _ := json.Marshal(object{"params": object{"sessionId": session, "update": object{"sessionUpdate": kind, "messageId": message, "content": object{"text": text, "type": "text"}}}})
	return adapter.Live{Type: kind, Frame: b}
}

func TestRowAhead(t *testing.T) {
	s, _ := database(t, "schema", "steps")
	r, now := reader(s)
	r.Live(chunk("step-1", "thought-A", true))
	r.Live(chunk("step-1", "start-A", false))
	u := refresh(t, r)
	if r.Held() != 0 || !r.checked || r.fallback || u.Entries[1].Events[1].Text.Text != "start-A end-A" {
		t.Fatal(u)
	}
	r.Result()
	r.Live(chunk("step-1", " end-A", false))
	*now = r.NextRead()
	if next := refresh(t, r); len(next.Entries) != 0 || next.Whole || r.Held() != 0 {
		t.Fatal("late double", next)
	}
	for _, f := range []adapter.Live{chunk("step-5", "\n\nafter-command", false), chunk("step-18", "\n⚠ agent executor error", false), chunk("step-1", " end-A", false)} {
		r, _ := reader(s)
		r.Live(f)
		refresh(t, r)
		if !r.checked || r.fallback {
			t.Fatal("missed framing", string(f.Frame))
		}
	}
}

func TestFallback(t *testing.T) {
	for _, broken := range []bool{true, false} {
		s, db := database(t, "schema", "steps")
		if broken {
			execSQL(t, db, "ALTER TABLE steps RENAME COLUMN status TO changed")
		}
		r, now := reader(s)
		r.Live(chunk("step-1", "real", false))
		u := refresh(t, r)
		if !r.fallback {
			t.Fatal("no fallback")
		}
		r.Live(chunk("step-1", " text", false))
		*now = now.Add(time.Second)
		next := refresh(t, r)
		if next.Whole || len(next.Entries) != 1 {
			t.Fatal(next)
		}
		e := next.Entries[0]
		n := len(e.Events)
		if n < 2 || e.Events[n-2].Text.Text != "real text" || e.Events[n-1].Notice.Code != "live-text" {
			t.Fatal(e)
		}
		fetched, err := r.Entry(t.Context(), u.Gen, e.ID)
		if err != nil || !reflect.DeepEqual(fetched, e) {
			t.Fatal(fetched, err)
		}
	}
}

func TestUnkeyed(t *testing.T) {
	s, _ := database(t, "schema", "question")
	r, now := reader(s)
	u := refresh(t, r)
	r.Live(chunk("", "choices", false))
	r.Live(adapter.Live{Type: "new", Unrecognized: true, Frame: []byte("{}")})
	*now = r.NextRead()
	next := refresh(t, r)
	if len(next.Entries) != 2 || next.Entries[0].ID <= u.Entries[1].ID || next.Entries[0].Events[0].Text.Text != "choices" || next.Entries[1].Events[0].Notice.Code != "unknown-event" {
		t.Fatal(next)
	}
	older, top, err := r.Before(t.Context(), u.Gen, next.Entries[1].ID)
	if err != nil || !top || len(older) != 3 || older[2].ID != next.Entries[0].ID {
		t.Fatal(older, top, err)
	}
}

// Choices are sometimes followed by the reply to an answer before a
// reader next runs. They belong at the tool that printed them.
func TestChoicesBeforeReply(t *testing.T) {
	s, _ := database(t, "schema", "question", "answered")
	r, _ := reader(s)
	r.Live(adapter.Live{Type: "tool_call_update", Frame: []byte(`{"params":{"update":{"toolCallId":"20000000-0000-4000-8000-000000000001"}}}`)})
	r.Live(chunk("", "choices", false))
	if r.Held() < len("choices") {
		t.Error("unaccounted frame")
	}
	r.Live(chunk("step-3", "after-answer", false))
	u := refresh(t, r)
	if len(u.Entries) != 4 || u.Entries[2].Events[0].Text.Text != "choices" || u.Entries[3].Events[0].Text.Text != "after-answer" {
		t.Fatal(u)
	}
}

func TestMissingRow(t *testing.T) {
	s, db := database(t, "schema", "steps")
	execSQL(t, db, "DELETE FROM steps WHERE idx=1")
	r, now := reader(s)
	r.Live(chunk("step-1", "start-A", false))
	u := refresh(t, r)
	if len(u.Entries) != 25 || r.NextRead().IsZero() {
		t.Fatal("not waiting for step 1")
	}
	fixture(t, db, "steps")
	*now = r.NextRead()
	next := refresh(t, r)
	if len(next.Entries) != 1 || next.Entries[0].Events[1].Text.Text != "start-A end-A" {
		t.Fatal(next)
	}
}

func TestChangedTrajectory(t *testing.T) {
	s, db := database(t, "schema", "steps")
	r, now := reader(s)
	r.Live(chunk("step-1", "foreign", false))
	r.Live(chunk("", "old", false))
	u := refresh(t, r)
	execSQL(t, db, "UPDATE trajectory_meta SET trajectory_id=?", id(9))
	*now = now.Add(time.Second)
	next := refresh(t, r)
	if !next.Whole || u.Gen == next.Gen || len(next.Entries) != 26 || next.Entries[1].Events[1].Text.Text != "start-A end-A" {
		t.Fatal("stale frames survived replacement")
	}
}
