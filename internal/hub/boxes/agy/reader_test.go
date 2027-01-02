package agy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/transcript/conv"
)

func reader(s Stored) (*Reader, *time.Time) {
	r := NewReader(s.Source())
	now := time.Unix(100, 0)
	r.now = func() time.Time { return now }
	return r, &now
}

func refresh(t testing.TB, r *Reader) conv.Update {
	t.Helper()
	u, err := r.Refresh(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func appendRows(t testing.TB, db *sql.DB, first, last int) {
	t.Helper()
	execSQL(t, db, `WITH RECURSIVE n(i) AS (SELECT ? UNION ALL SELECT i+1 FROM n WHERE i<?)
		INSERT INTO steps(idx,step_type,status,metadata,step_payload)
		SELECT i,step_type,status,metadata,step_payload FROM steps,n WHERE idx=3`, first, last)
}

func TestReader(t *testing.T) {
	s, db := database(t, "schema", "steps")
	r, now := reader(s)
	l, err := s.Source().Resolve(t.Context(), id(1), "step-1", "")
	if err != nil {
		t.Fatal(err)
	}
	r.Links = map[int64]Link{0: l}
	appendRows(t, db, 26, 160)
	u := refresh(t, r)
	if !u.Whole || u.FromStart || len(u.Entries) != 64 || u.Session != session || len(u.Gen) != 16 {
		t.Fatal("first page", u.Gen, len(u.Entries))
	}
	all := u.Entries
	for {
		older, top, err := r.Before(t.Context(), u.Gen, all[0].ID)
		if err != nil || len(older) == 0 {
			t.Fatal("earlier page", err)
		}
		all = append(older, all...)
		if top {
			break
		}
	}
	if len(all) != 161 || all[0].Events[0].User.Sends[0] != l.Line {
		t.Fatal(len(all))
	}
	for i, e := range all {
		if e.ID != int64(i+1)*spacing {
			t.Fatal("out of order", i, e)
		}
		for j, ev := range e.Events {
			if ev.ID.Off != e.ID || ev.ID.N != j || ev.UID == "" {
				t.Fatal(ev)
			}
		}
	}
	for _, i := range []int{0, 1, 2, 4, 160} {
		e, err := r.Entry(t.Context(), u.Gen, all[i].ID)
		if err != nil || !reflect.DeepEqual(e, all[i]) {
			t.Fatal(i, err, e)
		}
	}
	all[160].Events[0].Text.Text = "changed by caller"
	*now = now.Add(time.Second)
	if next := refresh(t, r); next.Whole || len(next.Entries) != 0 {
		t.Fatal("unstable copy", next)
	}
	execSQL(t, db, "DELETE FROM steps WHERE idx>=20")
	*now = now.Add(time.Second)
	if next := refresh(t, r); !next.Whole || next.Gen == u.Gen || len(next.Entries) != 20 {
		t.Fatal("stale page", next)
	}
	if _, err := r.Entry(t.Context(), u.Gen, all[0].ID); !errors.Is(err, ErrReplaced) {
		t.Fatal(err)
	}
}

func TestWatch(t *testing.T) {
	s, db := database(t, "schema", "background")
	r, now := reader(s)
	u := refresh(t, r)
	if len(u.Entries) != 3 || r.NextRead().IsZero() {
		t.Fatal(u)
	}
	r.Result()
	if r.NextRead() != now.Add(readApart) {
		t.Fatal(r.NextRead())
	}
	fixture(t, db, "finished")
	if early := refresh(t, r); len(early.Entries) != 0 {
		t.Fatal("rate limit ignored")
	}
	*now = r.NextRead()
	next := refresh(t, r)
	if next.Whole || len(next.Entries) != 3 || next.Entries[0].ID != u.Entries[1].ID || next.Entries[0].Events[1].Result == nil || next.Entries[2].Events[0].Text.Text != "out-of-turn" || !r.NextRead().IsZero() {
		t.Fatal(next)
	}
}

func TestOlderActive(t *testing.T) {
	s, db := database(t, "schema", "background")
	appendRows(t, db, 6, 103)
	r, now := reader(s)
	u := refresh(t, r)
	older, top, err := r.Before(t.Context(), u.Gen, u.Entries[0].ID)
	if err != nil || !top || r.NextRead().IsZero() {
		t.Fatal(err, top)
	}
	fixture(t, db, "finished")
	*now = r.NextRead()
	got := refresh(t, r)
	if len(got.Entries) != 1 || got.Entries[0].ID != older[1].ID || got.Entries[0].Events[1].Result == nil {
		t.Fatal(got)
	}
}

// A command above the page that was left alone is looked at once more as its process ends.
func TestInUse(t *testing.T) {
	s, db := database(t, "schema", "background")
	appendRows(t, db, 6, 103)
	s.Running = false
	r, now := reader(s)
	r.InUse(true)
	u := refresh(t, r)
	older, _, err := r.Before(t.Context(), u.Gen, u.Entries[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * lookFor)
	if got := refresh(t, r); len(got.Entries) != 0 {
		t.Fatal(got)
	}
	*now = now.Add(time.Second)
	r.InUse(false)
	if got := refresh(t, r); len(got.Entries) != 1 || got.Entries[0].ID != older[1].ID || got.Entries[0].Events[1].Result == nil {
		t.Fatal(got)
	}
}

func TestBoundedWatch(t *testing.T) {
	s, _ := database(t, "schema", "question")
	r, now := reader(s)
	refresh(t, r)
	if r.NextRead().IsZero() {
		t.Fatal("no retry")
	}
	*now = now.Add(lookFor)
	refresh(t, r)
	if !r.NextRead().IsZero() {
		t.Fatal("unbounded retry")
	}
}

func TestDeadline(t *testing.T) {
	s, _ := database(t, "schema", "steps")
	r, _ := reader(s)
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := r.Refresh(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	u := refresh(t, r)
	if _, _, err := r.Before(ctx, u.Gen, u.Entries[1].ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if _, err := r.Entry(ctx, u.Gen, u.Entries[0].ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

// Keep most of the bytes outside the last page. Exercise keyset paging
// and the separate cost of resolving one prompt while a writer is open.
func BenchmarkLarge(b *testing.B) {
	s, db := database(b, "schema", "steps")
	execSQL(b, db, `WITH RECURSIVE n(i) AS (SELECT 26 UNION ALL SELECT i+1 FROM n WHERE i<82000)
		INSERT INTO steps (idx,step_type,status,metadata,step_payload,render_info)
		SELECT i,step_type,status,metadata,step_payload,zeroblob(3540) FROM steps,n WHERE idx=3`)
	info, err := os.Stat(s.path())
	if err != nil {
		b.Fatal(err)
	}
	b.Logf("%d bytes", info.Size())
	b.Run("Newest", func(b *testing.B) {
		for b.Loop() {
			if u := refresh(b, NewReader(s.Source())); len(u.Entries) != 64 {
				b.Fatal(len(u.Entries))
			}
		}
	})
	r := NewReader(s.Source())
	u := refresh(b, r)
	b.Run("Earlier", func(b *testing.B) {
		for b.Loop() {
			if entries, _, err := r.Before(b.Context(), u.Gen, u.Entries[0].ID); err != nil || len(entries) != 64 {
				b.Fatal(err, len(entries))
			}
		}
	})
	b.Run("Resolve", func(b *testing.B) {
		for b.Loop() {
			if l, err := s.Source().Resolve(b.Context(), id(1), "step-1", ""); err != nil || l.Line == "" {
				b.Fatal(l, err)
			}
		}
	})
}

func TestHiddenLastStep(t *testing.T) {
	s, db := database(t, "schema", "question")
	execSQL(t, db, "DELETE FROM steps WHERE idx=2")
	plan := readStep(t, s, 1)
	// Keep the planner call and its metadata, changing only status.
	body := plan.Body
	body[3] = 8
	execSQL(t, db, "UPDATE steps SET status=8, step_payload=? WHERE idx=1", body)
	r, now := reader(s)
	u := refresh(t, r)
	if len(u.Entries) != 1 || r.NextRead().IsZero() {
		t.Fatal(u)
	}
	fixture(t, db, "question")
	execSQL(t, db, "DELETE FROM steps WHERE idx=2")
	*now = r.NextRead()
	if v := refresh(t, r); v.Whole || len(v.Entries) != 0 || v.Gen != u.Gen || !r.NextRead().IsZero() {
		t.Fatal(v)
	}
}

func TestReaderTimeout(t *testing.T) {
	s, _ := database(t, "schema", "steps")
	r, now := reader(s)
	if r.timeout != 5*time.Second {
		t.Fatal(r.timeout)
	}
	r.timeout = 0
	if _, err := r.Refresh(t.Context()); !errors.Is(err, context.DeadlineExceeded) || !r.NextRead().After(*now) {
		t.Fatal("deadline or retry missing", err, r.NextRead())
	}
	r.timeout = readFor
	*now = r.NextRead()
	u := refresh(t, r)
	if !u.Whole || len(u.Entries) != 26 {
		t.Fatal("retry did not recover", u)
	}
	r.timeout = 0
	if _, _, err := r.Before(t.Context(), u.Gen, u.Entries[1].ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if _, err := r.Entry(t.Context(), u.Gen, u.Entries[0].ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

// A message that the hub wrote and can't link yet is the first row after it that has its words.
func TestSentRow(t *testing.T) {
	s, db := database(t, "schema", "steps")
	r, now := reader(s)
	words := func(idx int64) [32]byte {
		return sha256.Sum256([]byte(readStep(t, s, idx).decode(true).Events[0].User.Text))
	}
	again := func(idx int) { // the first row's words once more
		t.Helper()
		execSQL(t, db, `INSERT INTO steps(idx,step_type,status,metadata,step_payload)
			SELECT ?,step_type,status,metadata,step_payload FROM steps WHERE idx=0`, idx)
	}
	appendRows(t, db, 26, 160)
	have := map[int64]conv.Entry{}
	is := func(idx int64, line string) {
		t.Helper()
		*now = now.Add(time.Minute)
		for _, e := range refresh(t, r).Entries {
			have[e.ID] = e
		}
		e := have[(idx+1)*spacing].Events[0]
		sum := sha256.Sum256([]byte(line))
		if line == "" && (e.User.From == nil || len(e.User.Sends) > 0) ||
			line != "" && (e.User.From != nil || !reflect.DeepEqual(e.User.Sends, []string{line}) || e.UID != fmt.Sprintf("%x:0", sum[:8])) {
			t.Fatalf("row %d: %+v %+v", idx, e, e.User)
		}
	}
	again(161)
	is(161, "")
	r.Sent = []Sent{{id(1), 161, words(0)}, {id(2), 160, sha256.Sum256([]byte("others"))}}
	is(161, "") // it was there before the one, and has other words than the other
	r.Sent = []Sent{{id(1), 160, words(0)}}
	is(161, id(1))
	r.Sent = append(r.Sent, Sent{id(3), 160, words(0)})
	is(161, "")
	r.Sent = r.Sent[:1]
	again(162) // as in a terminal
	is(162, "")
	is(161, id(1))
	r.Sent = append(r.Sent, Sent{id(2), 161, words(0)}) // or the same again
	is(162, id(2))
	is(161, id(1))
	// Once the row isn't on the newest page any more, the next with the words isn't the message's. A
	// reader that begins there takes it for the last one's.
	appendRows(t, db, 163, 300)
	again(301)
	is(301, "")
	r, now = reader(s)
	r.Sent = []Sent{{id(1), 160, words(0)}, {id(2), 161, words(0)}}
	is(301, id(2))
	l, err := s.Source().Resolve(t.Context(), id(1), "step-1", "")
	if err != nil || l.Idx != 0 {
		t.Fatal(l, err)
	}
	// Now the hub knows better.
	l.Idx = 301
	r.Links = map[int64]Link{301: l}
	is(301, id(1))
	r.Sent, r.Links = nil, nil
	is(301, "")
}
