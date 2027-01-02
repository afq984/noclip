package boxes

import (
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// What the app is told follows the records, and each change has a new version.
func TestSendStates(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	f.paired(t, "device")
	f.paired(t, "other")
	b, k := f.claudeAgent(t)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	b = f.want(t, b.ID, "running", 1, 1, "i")
	var n int
	var version int64
	// reads checks the latest message, which has changed since the last look.
	reads := func(want string) {
		t.Helper()
		s, ok, err := ReadSend(ctx, f.db, "device", testRID(n))
		check(t, err)
		got := strings.TrimSpace(fmt.Sprintf("%s %s %s %s", s.State, s.Outcome, s.Reason, strings.Join(s.Receipt, " ")))
		if want = strings.Join(strings.Fields(want), " "); !ok || strings.Join(strings.Fields(got), " ") != want || s.Kind != "text" || s.At == 0 {
			t.Fatalf("message %d reads %q, want %q: %+v", n, got, want, s)
		}
		if s.Version <= version {
			t.Fatalf("message %d reads %q at version %d, after %d", n, got, s.Version, version)
		}
		version = s.Version
		// The line's name is there from the start, unless nothing was to be sent.
		var line string
		check(t, f.db.DB.QueryRow(`SELECT coalesce(r.line_id,'') FROM box_sends m LEFT JOIN box_requests r USING(box,hub_id)
			WHERE m.device_id='device' AND m.rid=?`, testRID(n)).Scan(&line))
		if uid := adapter.UID(line) + ":0"; line == "" && s.PromptUID != "" || line != "" && s.PromptUID != uid {
			t.Fatalf("message %d of line %q has the uid %q", n, line, s.PromptUID)
		}
	}
	send := func() input {
		t.Helper()
		n++
		s := prompt(b, k)
		s.RID = testRID(n)
		f.admitted(t, s)
		reads("queued")
		heads, err := f.holdHeads(ctx, b)
		check(t, err)
		w, sent, err := f.dispatchHeld(ctx, heads[0])
		check(t, err)
		if !sent {
			t.Fatal("not sent")
		}
		reads("sending")
		return w
	}
	hear := func(w input, kind, body string) {
		t.Helper()
		p := f.point(t, k)
		e := event{End: p.Stdout + 1, Kind: kind, Correlation: w.LineID, Version: 1, Payload: []byte(body)}
		check(t, f.observe(ctx, k, p, prefix{[]byte("x"), []event{e}}, prefix{}, p.decoder))
	}
	for _, c := range []struct {
		outcome client.Outcome
		said    [][2]string // what is heard, and what the message reads then
	}{
		{client.Written, [][2]string{{"receipt queued", "done delivered acknowledged"}, {"receipt started", "done delivered acknowledged started"},
			{"listed user_message_uuids", "done delivered acknowledged started"}}},
		{client.Written, [][2]string{{"receipt queued", "done delivered acknowledged"}, {"listed cancelled", "done delivered acknowledged cancelled"}}},
		{client.Written, [][2]string{{"listed still_queued", "sending"}, {"receipt discarded", "done delivered discarded"}}},
		{client.Written, [][2]string{{"receipt refused", "done failed refused"}}},
		{client.Written, [][2]string{{"receipt queued", "done delivered acknowledged"}, {"receipt refused", "done failed acknowledged refused"}}},
		{client.Unknown, [][2]string{{"receipt queued", "done delivered acknowledged"}}},
	} {
		w := send()
		check(t, f.settleInput(ctx, w, c.outcome))
		if c.outcome == client.Unknown {
			reads("done unknown")
		} else {
			reads("sending")
		}
		for _, said := range c.said {
			kind, fact, _ := strings.Cut(said[0], " ")
			key := "state"
			if kind == "listed" {
				key = "list"
			}
			hear(w, kind, `{"`+key+`":"`+fact+`"}`)
			reads(said[1])
			if fact == "refused" || fact == "cancelled" {
				x := msgServer{m: &Manager{store: f.db}, box: b.ID}
				row, err := x.turnStatus(ctx, "device", testRID(n))
				check(t, err)
				if row.State != "discarded" || row.Detail != fact {
					t.Fatal(row)
				}
			}
		}
		// Nothing goes after an unknown write. The next one needs an open agent.
		f.exec(t, "UPDATE box_inputs SET outcome='written'; UPDATE box_processes SET input_state='open',exit_unknown=0")
	}

	// A receipt can come before the box's answer about the write.
	w := send()
	hear(w, "receipt", `{"state":"queued"}`)
	reads("sending acknowledged")
	check(t, f.settleInput(ctx, w, client.Written))
	reads("done delivered acknowledged")

	// Refused at once, and of another device.
	n++
	s := prompt(b, k)
	s.RID, s.Text = testRID(n), strings.Repeat("x", limits.Text+1)
	f.admitted(t, s)
	reads("done refused too_large")
	n++
	s.RID, s.HeldMS = testRID(n), sendMaxHeld+1
	f.admitted(t, s)
	reads("done expired held_too_long")
	s.Device = "other"
	f.admitted(t, s)

	// The run ends. Only what was still open changes.
	quiet := send()
	check(t, f.settleInput(ctx, quiet, client.Written))
	reads("sending")
	f.exec(t, "UPDATE box_processes SET exit_unknown=1")
	x := msgServer{m: &Manager{store: f.db}, box: b.ID}
	row, err := x.turnStatus(ctx, "device", testRID(n))
	check(t, err)
	if row.State != "error" || row.Detail != "exit_unknown" {
		t.Fatal(row)
	}
	f.exec(t, "UPDATE box_processes SET exit_unknown=0")
	before := version
	n++
	s = prompt(b, k)
	s.RID = testRID(n)
	f.admitted(t, s)
	reads("queued")
	since := func(after int64, limit int, want string) {
		t.Helper()
		all, err := SendsSince(ctx, f.db, "device", after, limit)
		check(t, err)
		var got []string
		last := after
		for _, s := range all {
			if s.Version <= last {
				t.Fatalf("version %d after %d", s.Version, last)
			}
			last = s.Version
			got = append(got, s.RID[len(s.RID)-1:]+" "+s.State+" "+s.Outcome)
		}
		if strings.Join(got, ", ") != want {
			t.Fatalf("since %d: %q, want %q", after, got, want)
		}
	}
	since(before, 100, "b queued ")
	check(t, f.ended(ctx, b, "exited", false))
	reads("done refused agent_gone")
	n--
	version = before
	reads("done unconfirmed")
	since(before, 100, "a done unconfirmed, b done refused")
	since(before, 1, "b done refused")
	since(1<<40, 100, "")
	if _, ok, err := ReadSend(ctx, f.db, "other", testRID(1)); ok || err != nil {
		t.Fatal("another device's message", ok, err)
	}
}

// queryPlan is how SQLite would run a query: a line for each table it reads.
func queryPlan(t *testing.T, db *sql.DB, query string) (plan []string) {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, make([]any, strings.Count(query, "?"))...)
	check(t, err)
	defer rows.Close()
	for rows.Next() {
		var id, parent, unused int
		var detail string
		check(t, rows.Scan(&id, &parent, &unused, &detail))
		if (strings.HasPrefix(detail, "SEARCH ") || strings.HasPrefix(detail, "SCAN ")) && detail != "SCAN CONSTANT ROW" && !strings.Contains(detail, "subquery") { // SEARCH or SCAN
			plan = append(plan, detail)
		}
	}
	check(t, rows.Err())
	return plan
}

// What reads a box's or a run's history finds its rows by a request, a turn or a place in
// the output, or reads the answers to control requests, which are few. With a
// join the other way round it walks all turns of the box.
func TestQueriesStayBounded(t *testing.T) {
	p := newOutputPeer(t)
	for name, query := range map[string]string{"idle": idleCheck, "interrupted": interruptCheck, "receipt": receiptStatus, "following": followingResults, "states": sendStates + "m.rid=?", "hitters": hitters,
		"old holds": selectInput + whereOld + " ORDER BY r.hub_id", "heads": selectInput + whereHead + " ORDER BY r.hub_id",
		"written since": writtenSince, "unsettled": unsettled, "next above": nextAbove} {
		plan := queryPlan(t, p.db.DB, query)
		if name == "following" {
			if len(plan) != 1 || !strings.Contains(plan[0], "end_offset>?") {
				t.Fatal(name, plan)
			}
			continue
		}
		if len(plan) < 5 && (name != "idle" || len(plan) != 3) {
			t.Fatal(name, plan)
		}
		for _, step := range plan {
			if name == "idle" && strings.Contains(step, "end_offset>?") {
				continue
			}
			if name == "interrupted" && (strings.Contains(step, "INDEX box_request_job (box=? AND job=?)") ||
				strings.Contains(step, "PRIMARY KEY (box=? AND instance=? AND process=? AND stream=?)")) {
				// Only this job's stop/interrupt controls and the tail of this process's output.
				continue
			}
			if name == "receipt" && (step == "SEARCH n USING PRIMARY KEY (box=? AND agent=?)" || step == "SEARCH a USING PRIMARY KEY (box=? AND job=?) LEFT-JOIN") {
				continue
			}
			if !regexp.MustCompile(`hub_id=\?|hub_id>\?|SCAN json_each |^SCAN [dn]$|request_key=\?|rid=\?|turn=\?|end_offset<\?|input_id>\?|^SEARCH [ac] .*kind=\?|INDEX box_request_held |^SEARCH s USING INDEX sqlite_autoindex_box_starts|^SEARCH (p|q|d|b|f|boxes|devices|box_drivers|box_instances|box_processes|agent_models|agent_starts) |INDEX box_pending_input `).MatchString(step) &&
				(name != "unsettled" || step != "SEARCH r USING INDEX box_request_job (box=? AND job=?)") { // the run that ends, once
				t.Errorf("%s: %s", name, step)
			}
		}
	}
}
