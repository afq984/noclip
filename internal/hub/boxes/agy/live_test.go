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
	if r.Held() != 0 || !r.checked || u.Entries[1].Events[1].Text.Text != "start-A end-A" {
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
		if !r.checked {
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
		if broken {
			if u.Whole || len(u.Entries) > 0 || r.NextRead().IsZero() {
				t.Fatal("first failure", u)
			}
			*now = r.NextRead()
			u = refresh(t, r)
		}
		if len(u.Entries) == 0 {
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
// reader next runs. The question already contains the choices.
func TestChoicesBeforeReply(t *testing.T) {
	s, _ := database(t, "schema", "question", "answered")
	r, _ := reader(s)
	r.Live(adapter.Live{Type: "tool_call_update", Frame: []byte(`{"params":{"update":{"toolCallId":"20000000-0000-4000-8000-000000000001","name":"ask_question","status":"pending"}}}`)})
	r.Live(chunk("", "choices", false))
	if r.Held() != 0 {
		t.Error("kept a second copy of the choices")
	}
	r.Live(chunk("step-3", "after-answer", false))
	u := refresh(t, r)
	if len(u.Entries) != 3 || len(u.Entries[1].Events[0].Call.Questions) != 1 || u.Entries[2].Events[0].Text.Text != "after-answer" {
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

func TestWholePageStartsWithNewestBatch(t *testing.T) {
	s, db := database(t, "schema", "steps")
	execSQL(t, db, "DELETE FROM steps WHERE idx>3")
	r, now := reader(s)
	r.Live(chunk("step-3", "before-command", false))
	r.Live(chunk("", "standalone", false))
	refresh(t, r)
	fixture(t, db, "steps")
	appendRows(t, db, 26, 300)
	r.Live(chunk("step-3", "late", false))
	*now = r.NextRead()
	u := refresh(t, r)
	if !u.Whole || u.FromStart || len(u.Entries) != 64 || u.Entries[0].ID != 238*spacing {
		t.Fatal("old frame moved page start", len(u.Entries), u.Entries[0].ID)
	}
	all := u.Entries
	for {
		old, top, err := r.Before(t.Context(), u.Gen, all[0].ID)
		if err != nil || len(old) == 0 {
			t.Fatal(err)
		}
		all = append(old, all...)
		if top {
			break
		}
	}
	if len(all) != 302 || all[4].Events[0].Text.Text != "standalone" {
		t.Fatal(len(all))
	}
	for i, e := range all {
		if i == 4 {
			continue
		}
		if i > 4 {
			i--
		}
		if e.ID != int64(i+1)*spacing {
			t.Fatal("gap", i, e.ID)
		}
	}
}

func TestLateCommand(t *testing.T) {
	for _, action := range []string{"update", "exit", "before"} {
		t.Run(action, func(t *testing.T) {
			s, db := database(t, "schema", "background")
			r, now := reader(s)
			refresh(t, r)
			appendRows(t, db, 6, 103)
			*now = now.Add(lookFor + time.Second)
			u := refresh(t, r)
			if !r.NextRead().IsZero() {
				t.Fatal("unbounded polling")
			}
			fixture(t, db, "finished")
			if action == "before" {
				older, _, err := r.Before(t.Context(), u.Gen, u.Entries[0].ID)
				if err != nil || len(older[1].Events) != 2 || older[1].Events[1].Result == nil {
					t.Fatal("old page", err)
				}
				return
			}
			if action == "exit" {
				r.Ended()
			} else {
				r.Live(adapter.Live{Type: "tool_call_update", Frame: []byte(`{"params":{"update":{"toolCallId":"20000000-0000-4000-8000-000000000001","status":"completed"}}}`)})
			}
			*now = r.NextRead()
			got := refresh(t, r)
			if got.Whole || len(got.Entries) != 1 || got.Entries[0].ID != 3*spacing || len(got.Entries[0].Events) != 2 || got.Entries[0].Events[1].Result == nil {
				t.Fatal("missed late completion", got)
			}
		})
	}
}
func TestRetryMidReply(t *testing.T) {
	s, db := database(t, "schema", "overlap")
	r, now := reader(s)
	first := refresh(t, r)
	execSQL(t, db, "ALTER TABLE steps RENAME TO hidden")
	r.Live(chunk("step-1", "after-end", false))
	*now = r.NextRead()
	if u := refresh(t, r); u.Whole || len(u.Entries) != 0 || r.NextRead().IsZero() {
		t.Fatal("one failed read changed the page or stopped retries", u)
	}
	execSQL(t, db, "ALTER TABLE hidden RENAME TO steps")
	*now = r.NextRead()
	if u := refresh(t, r); u.Whole || len(u.Entries) != 0 || r.Held() != 0 {
		t.Fatal("did not recover", u)
	}
	e, err := r.Entry(t.Context(), first.Gen, 2*spacing)
	if err != nil || !reflect.DeepEqual(e, first.Entries[1]) {
		t.Fatal("lost prefix", e, err)
	}
}

func TestCompareAtFinish(t *testing.T) {
	s, db := database(t, "schema", "early")
	r, now := reader(s)
	r.Live(chunk("step-1", "after-end", false))
	u := refresh(t, r)
	if len(u.Entries) != 2 || !u.Entries[1].Writing || u.Entries[1].Events[0].Text.Text != "before-end" || len(u.Entries[1].Events) != 1 || r.checked {
		t.Fatal("compared unfinished reply", u)
	}
	fixture(t, db, "overlap")
	*now = r.NextRead()
	u = refresh(t, r)
	if !r.checked || r.Held() != 0 || u.Entries[0].Events[0].Text.Text != "before-endafter-end" {
		t.Fatal(u)
	}
}

func TestUnknownFormatKeepsLiveText(t *testing.T) {
	s, db := database(t, "schema", "overlap")
	execSQL(t, db, "UPDATE steps SET step_format=1 WHERE idx=1")
	r, now := reader(s)
	r.Live(chunk("step-1", "after-end", false))
	u := refresh(t, r)
	if len(u.Entries) != 5 || u.Entries[1].Events[0].Notice.Code != "unknown-format" ||
		u.Entries[2].Events[0].Text.Text != "after-end" || u.Entries[2].Events[1].Notice.Code != "live-text" || r.NextRead().IsZero() {
		t.Fatal("expected live text below unreadable row and a retry", u)
	}
	execSQL(t, db, "UPDATE steps SET step_format=0 WHERE idx=1")
	*now = r.NextRead()
	next := refresh(t, r)
	if !next.Whole || len(next.Entries) != 4 || next.Entries[1].Events[0].Text.Text != "before-endafter-end" || r.Held() != 0 || !r.NextRead().IsZero() {
		t.Fatal("live copy survived recovery", next)
	}
}

func TestKilledReplyOneChunkBehind(t *testing.T) {
	s, _ := database(t, "schema", "early")
	r, now := reader(s)
	r.Live(chunk("step-1", "before-end", false))
	r.Live(chunk("step-1", "after-end", false))
	if u := refresh(t, r); len(u.Entries) != 2 || !u.Entries[1].Writing {
		t.Fatal("unexpected fallback while writing", u)
	}
	r.Ended()
	*now = r.NextRead()
	u := refresh(t, r)
	if u.Whole || len(u.Entries) != 2 || u.Entries[0].Writing || u.Entries[0].Events[0].Text.Text != "before-end" ||
		u.Entries[0].Events[1].Notice.Code != "cut-off" || u.Entries[1].Events[0].Text.Text != "before-endafter-end" ||
		u.Entries[1].Events[1].Notice.Code != "live-text" || r.NextRead().IsZero() {
		t.Fatal("expected saved prefix and complete live text after exit", u)
	}
}

func TestRecoverMismatch(t *testing.T) {
	s, db := database(t, "schema", "steps")
	r, now := reader(s)
	r.Live(chunk("step-1", "after-end", false))
	u := refresh(t, r)
	if len(u.Entries) != 27 || u.Entries[1].Events[1].Text.Text != "start-A end-A" ||
		u.Entries[2].Events[0].Text.Text != "after-end" || u.Entries[2].Events[1].Notice.Code != "live-text" || r.NextRead().IsZero() {
		t.Fatal("expected both saved and live text", len(u.Entries))
	}
	fixture(t, db, "overlap")
	*now = r.NextRead()
	next := refresh(t, r)
	if !next.Whole || next.Gen == u.Gen || len(next.Entries) != 26 || next.Entries[1].Events[0].Text.Text != "before-endafter-end" || r.Held() != 0 {
		t.Fatal("live copy not retired", next)
	}
}

func TestPersistentReadFailure(t *testing.T) {
	s, db := database(t, "schema", "overlap")
	r, now := reader(s)
	first := refresh(t, r)
	execSQL(t, db, "ALTER TABLE steps RENAME TO hidden")
	r.Live(chunk("step-1", "after-end", false))
	*now = r.NextRead()
	refresh(t, r)
	*now = r.NextRead()
	live := refresh(t, r)
	if live.Whole || len(live.Entries) != 1 || live.Entries[0].ID <= first.Entries[1].ID || live.Entries[0].Events[1].Notice.Code != "live-text" {
		t.Fatal(live)
	}
	execSQL(t, db, "ALTER TABLE hidden RENAME TO steps")
	*now = r.NextRead()
	u := refresh(t, r)
	if !u.Whole || !reflect.DeepEqual(first.Entries, u.Entries) || r.Held() != 0 || !r.NextRead().IsZero() {
		t.Fatal("persistent failure survived recovery", u)
	}
}

func TestUnknownEvents(t *testing.T) {
	s, _ := database(t, "schema", "steps")
	r, now := reader(s)
	unknown := func(kind string) { r.Live(adapter.Live{Type: kind, Unrecognized: true, Frame: []byte("{}")}) }
	for range 5000 {
		unknown("future")
	}
	u := refresh(t, r)
	if len(u.Entries) != 27 || u.Entries[26].Events[0].Notice.Text != "future" {
		t.Fatal(len(u.Entries))
	}
	unknown("future")
	unknown("another")
	*now = r.NextRead()
	v := refresh(t, r)
	if len(v.Entries) != 1 || v.Entries[0].Events[0].Notice.Text != "another" {
		t.Fatal(v)
	}
}

func TestMatchOnEarlierPage(t *testing.T) {
	s, db := database(t, "schema", "steps")
	r, now := reader(s)
	r.Live(chunk("step-1", "after-end", false))
	u := refresh(t, r)
	if len(u.Entries) != 27 {
		t.Fatal("missing initial fallback")
	}
	appendRows(t, db, 26, 100)
	*now = now.Add(lookFor + time.Second)
	u = refresh(t, r)
	if !u.Whole || len(u.Entries) != 64 || !r.NextRead().IsZero() {
		t.Fatal("unexpected newest page", len(u.Entries))
	}
	fixture(t, db, "overlap")
	older, top, err := r.Before(t.Context(), u.Gen, u.Entries[0].ID)
	if err != nil || !top || len(older) != 37 || older[1].Events[0].Text.Text != "before-endafter-end" || r.Held() != 0 {
		t.Fatal("stale earlier fallback", err, len(older), r.Held())
	}
}

func TestGapAfterEmptyPage(t *testing.T) {
	s, db := database(t, "schema")
	r, now := reader(s)
	r.Live(chunk("", "first", false))
	refresh(t, r)
	fixture(t, db, "steps")
	appendRows(t, db, 26, 100)
	*now = now.Add(time.Second)
	u := refresh(t, r)
	if !u.Whole || len(u.Entries) != 64 || u.Entries[0].ID != 38*spacing {
		t.Fatal("gap after empty file", u.Whole, len(u.Entries))
	}
}
