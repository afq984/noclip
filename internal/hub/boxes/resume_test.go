package boxes

import (
	"errors"
	"strings"
	"testing"
)

func (f *fixture) original(t *testing.T, b box, agent, operation string, id uint64, process int) start {
	t.Helper()
	i := agentIntent("first-"+agent, agent, "")
	i.Harness, i.Operation = "claude", operation
	if operation == "attach" {
		i.RequestedSession = "external-" + agent
	}
	s := f.plan(t, b, i, id)
	s.Starter, s.StockVersion, s.SnapshotPolicy = "original", 3, "off"
	if operation == "create" {
		s.Session, s.SnapshotPolicy = "generated-"+agent, "default"
	}
	s.Resolved = startChoices{Folder: "/work", Mode: "auto", Model: "preferred"}
	check(t, f.saveStart(t.Context(), s, s.Pending))
	if process == 0 {
		check(t, f.settleStart(t.Context(), s.startKey, "notStarted", 0))
	} else {
		check(t, f.settleStart(t.Context(), s.startKey, "started", process))
	}
	return s
}

func resumeIntent(origin start, key, turn string) startIntent {
	return startIntent{Source: "other", Key: key, Kind: "agent", Operation: "resume",
		Harness: origin.Harness, Agent: origin.Agent, RequestedSession: origin.Session,
		ExpectedJob: origin.Job, OriginJob: origin.Job, OriginTurn: turn}
}

func (f *fixture) exit(t *testing.T, s start, process int) {
	t.Helper()
	// Supply the drain and, for a suspended job, the approved loss and completed cleanup.
	f.exec(t, `INSERT INTO box_stream_ranges SELECT box,instance,process,stream,'loss',start_offset,NULL,'discard',''
		FROM box_stream_ranges WHERE box=? AND instance=? AND process=? AND kind='fault'`, s.Box, s.Instance, process)
	f.exec(t, `UPDATE box_processes SET exit_code=1,stdout_eof=1,stderr_eof=1,forget_state='forgotten',
		stdout_gap=EXISTS(SELECT 1 FROM box_stream_ranges WHERE box=?1 AND instance=?2 AND process=?3 AND stream='stdout'),
		stderr_gap=EXISTS(SELECT 1 FROM box_stream_ranges WHERE box=?1 AND instance=?2 AND process=?3 AND stream='stderr')
		WHERE box=?1 AND instance=?2 AND process=?3`, s.Box, s.Instance, process)
	check(t, f.end(t, s.startKey))
}

// Supply the target that release records only for a ready job.
func (f *fixture) released(t *testing.T, b box, operation, turn string) start {
	t.Helper()
	s := f.original(t, b, "a", operation, 1, 7)
	f.exit(t, s, 7)
	f.exec(t, `UPDATE box_drivers SET turn=nullif(?1,''),resume_job=job,resume_turn=nullif(?1,'')
		WHERE box=?2 AND job=?3`, turn, b.ID, s.Job)
	return s
}

func TestAgentIDSpent(t *testing.T) {
	for _, op := range []string{"create", "attach"} {
		t.Run(op, func(t *testing.T) {
			f, ctx := newFixture(t), t.Context()
			b := f.live(t, "i")
			a := f.original(t, b, "a", op, 1, 0)
			f.reopen(t)
			f.saved(t, b, a, "notStarted", 0)
			_, err := f.planStart(ctx, b, resumeIntent(a, "resume", ""))
			refused(t, "origin that never started", err)
			again := a
			again.Key, again.Job, again.ID = "fresh", "new", 2
			if op == "create" {
				again.Session = "fresh-session"
			}
			refused(t, "spent "+op+" agent", f.saveStart(ctx, again, again.Pending))
			f.wantDriver(t, a, "ended", a.Session, 0)
			again.Agent = "new-agent"
			check(t, f.saveStart(ctx, again, again.Pending))
			f.saved(t, b, again, "pending", 0)
		})
	}
}

func TestResumeIntent(t *testing.T) {
	i := startIntent{Source: "device", Key: "resume", Kind: "agent", Agent: "a", Harness: "claude",
		Operation: "resume", ExpectedJob: "b", OriginJob: "a", RequestedSession: "session"}
	for name, edit := range map[string]func(*startIntent){
		"session":      func(q *startIntent) { q.RequestedSession = "" },
		"latest":       func(q *startIntent) { q.ExpectedJob = "" },
		"origin":       func(q *startIntent) { q.OriginJob = "" },
		"folder":       func(q *startIntent) { q.Requested.Folder = "/work" },
		"mode":         func(q *startIntent) { q.Requested.Mode = "auto" },
		"model":        func(q *startIntent) { q.Requested.Model = "default" },
		"extra latest": func(q *startIntent) { q.Operation, q.OriginJob = "attach", "" },
		"extra origin": func(q *startIntent) { q.Operation, q.ExpectedJob = "attach", "" },
		"extra turn":   func(q *startIntent) { q.Operation, q.ExpectedJob, q.OriginJob, q.OriginTurn = "attach", "", "", "t" },
	} {
		q := i
		edit(&q)
		if q.valid() {
			t.Errorf("accepted invalid %s", name)
		}
	}
}

func TestResumeReplace(t *testing.T) {
	for _, tc := range []struct{ op, turn string }{{"create", ""}, {"attach", "open"}} {
		t.Run(tc.op, func(t *testing.T) {
			f, ctx := newFixture(t), t.Context()
			b := f.live(t, "i")
			a := f.released(t, b, tc.op, tc.turn)
			f.reopen(t)
			i := resumeIntent(a, "b", tc.turn)
			i.AcceptIncompleteScan = true
			first := f.save(t, b, i, 2)
			if first.Resolved != a.Resolved || first.Starter != a.Starter || first.StockVersion != a.StockVersion ||
				first.SnapshotPolicy != a.SnapshotPolicy || first.Session != a.Session {
				t.Fatalf("lost launch choices: %+v from %+v", first, a)
			}
			f.wantDriver(t, first, "starting", a.Session, 0)
			check(t, f.settleStart(ctx, first.startKey, "notStarted", 0))
			f.reopen(t)
			f.wantDriver(t, first, "ended", a.Session, 0)
			// Plan again with the current counter. Only the latest job changed.
			i.Key = "c"
			stale := f.plan(t, b, i, 3)
			refused(t, "stale latest job", f.saveStart(ctx, stale, stale.Pending))
			i.ExpectedJob = first.Job
			second := f.save(t, b, i, 3)
			f.reopen(t)
			f.saved(t, b, second, "pending", 0)
			f.wantDriver(t, second, "starting", a.Session, 0)
			check(t, f.settleStart(ctx, second.startKey, "started", 8))
			f.wantDriver(t, second, "live", a.Session, 8)
			refused(t, "old release", f.end(t, a.startKey))
			// Exit before readiness. The started attempt still isn't the origin.
			f.exit(t, second, 8)
			f.wantDriver(t, second, "ended", a.Session, 8)
			i.Key, i.ExpectedJob = "d", second.Job
			wrong := i
			wrong.OriginJob = second.Job
			stale = f.plan(t, b, wrong, 4)
			refused(t, "stale origin", f.saveStart(ctx, stale, stale.Pending))
			third := f.save(t, b, i, 4)
			check(t, f.settleStart(ctx, third.startKey, "unknown", 0))
			f.reopen(t)
			f.wantDriver(t, third, "unknown", a.Session, 0)
			f.saved(t, b, a, "started", 7)
			f.saved(t, b, first, "notStarted", 0)
			f.saved(t, b, second, "started", 8)
			f.saved(t, b, third, "unknown", 0)
			for name, edit := range map[string]func(*startIntent){
				"latest": func(q *startIntent) { q.ExpectedJob = first.Job },
				"origin": func(q *startIntent) { q.OriginJob = second.Job },
				"turn":   func(q *startIntent) { q.OriginTurn = "other" },
				"scan":   func(q *startIntent) { q.AcceptIncompleteScan = false },
			} {
				q := i
				edit(&q)
				_, err := f.planStart(ctx, b, q)
				refused(t, "retry changed "+name, err)
			}
			i.Key, i.ExpectedJob = "e", third.Job
			stale = f.plan(t, b, i, 5)
			refused(t, "uncertain driver", f.saveStart(ctx, stale, stale.Pending))
		})
	}
}

func TestResumeGuards(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	a := f.released(t, b, "attach", "open")
	i := resumeIntent(a, "b", "open")
	s := f.plan(t, b, i, 2)
	for name, edit := range map[string]func(*start){
		"turn":    func(p *start) { p.OriginTurn = "other" },
		"idle":    func(p *start) { p.OriginTurn = "" },
		"starter": func(p *start) { p.Starter = "new" },
		"version": func(p *start) { p.StockVersion++ },
		"policy":  func(p *start) { p.SnapshotPolicy = "default" },
		"folder":  func(p *start) { p.Resolved.Folder = "/new" },
		"mode":    func(p *start) { p.Resolved.Mode = "new" },
		"model":   func(p *start) { p.Resolved.Model = "new" },
	} {
		bad := s
		edit(&bad)
		if err := f.saveStart(ctx, bad, bad.Pending); !errors.Is(err, errStale) {
			t.Fatalf("changed %s: want stale, got %v", name, err)
		}
	}
	for _, tc := range []struct{ change, restore string }{
		{"disposition='live'", "disposition='ended'"},
		{"agent='other'", "agent='a'"},
		{"harness='other'", "harness='claude'"},
		{"session='other'", "session='external-a'"},
		{"resume_turn=NULL", "resume_turn='open'"},
	} {
		f.exec(t, "UPDATE box_drivers SET "+tc.change)
		refused(t, tc.change, f.saveStart(ctx, s, s.Pending))
		f.exec(t, "UPDATE box_drivers SET "+tc.restore)
	}
	// The original job alone doesn't establish that it reached readiness.
	f.exec(t, "UPDATE box_drivers SET resume_job=NULL,resume_turn=NULL")
	idle := s
	idle.OriginTurn = ""
	refused(t, "missing target", f.saveStart(ctx, idle, idle.Pending))
	f.exec(t, "UPDATE box_drivers SET resume_job=job,resume_turn='open'")
	check(t, f.saveStart(ctx, s, s.Pending))
	f.wantDriver(t, s, "starting", s.Session, 0)
	check(t, f.settleStart(ctx, s.startKey, "notStarted", 0))
	f.exec(t, "DELETE FROM box_drivers")
	i.Key, i.ExpectedJob = "again", s.Job
	missing := f.plan(t, b, i, 3)
	refused(t, "missing driver", f.saveStart(ctx, missing, missing.Pending))
}

func TestResumeScope(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b, z := f.live(t, "i"), f.live(t, "i")
	// Same job, agent, session and instance in two boxes.
	for _, current := range []box{b, z} {
		k := f.claude(t, current, "a", 1)
		f.exec(t, "UPDATE box_processes SET exit_code=0,stdout_eof=1,stderr_eof=1,forget_state='pending' WHERE box=?", current.ID)
		check(t, f.end(t, k.startKey))
	}
	f.exec(t, "UPDATE box_drivers SET resume_job=job")
	a, err := f.planStart(ctx, b, startIntent{Source: "device", Key: "a", Kind: "agent",
		Agent: "a", Harness: "claude", Operation: "create"})
	check(t, err)
	i := resumeIntent(a, "b", "")
	first := f.save(t, b, i, 2)
	check(t, f.settleStart(ctx, first.startKey, "notStarted", 0))
	i.Key, i.ExpectedJob = "c", first.Job
	s := f.plan(t, b, i, 3)
	// Even a matching target cannot make a failed start an origin.
	f.exec(t, "UPDATE box_drivers SET resume_job=job WHERE box=?", b.ID)
	bad := s
	bad.OriginJob = first.Job
	refused(t, "origin that never started", f.saveStart(ctx, bad, bad.Pending))
	f.exec(t, "UPDATE box_drivers SET resume_job=? WHERE box=?", a.Job, b.ID)
	// Each reference must still name the same agent and session at save.
	for _, job := range []string{a.Job, first.Job} {
		for _, field := range []string{"agent", "session"} {
			f.exec(t, "UPDATE box_starts SET "+field+"='different' WHERE box=? AND job=?", b.ID, job)
			refused(t, field+" on "+job, f.saveStart(ctx, s, s.Pending))
			f.exec(t, "UPDATE box_starts SET "+field+"='a' WHERE box=? AND job=?", b.ID, job)
		}
	}
	// Block the next attempt while another agent holds this session.
	attach := agentIntent("hold", "holder", a.Session)
	attach.Harness, attach.Operation = "claude", "attach"
	holder := f.plan(t, b, attach, 3)
	holder.Starter, holder.StockVersion, holder.SnapshotPolicy, holder.Resolved = "user", 1, "off", a.Resolved
	check(t, f.saveStart(ctx, holder, holder.Pending))
	check(t, f.settleStart(ctx, holder.startKey, "started", 2))
	s = f.plan(t, b, i, 4)
	refused(t, "occupied session", f.saveStart(ctx, s, s.Pending))
	f.exit(t, holder, 2)
	check(t, f.saveStart(ctx, s, s.Pending))
	f.wantDriver(t, s, "starting", s.Session, 0)
	// The other box can still resume its own idle job.
	other := f.save(t, z, resumeIntent(a, "b", ""), 2)
	f.wantDriver(t, other, "starting", a.Session, 0)
}

func TestResumeConstraints(t *testing.T) {
	f := newFixture(t)
	b, other := f.live(t, "i"), f.live(t, "i")
	a := f.released(t, b, "create", "open")
	z := f.released(t, other, "create", "open")
	s := f.save(t, b, resumeIntent(a, "b", "open"), 2)
	for _, tc := range []struct{ table, job, change string }{
		{"box_starts", s.Job, "expected_job=NULL"},
		{"box_starts", s.Job, "origin_job=NULL"},
		{"box_starts", s.Job, "expected_job=job"},
		{"box_starts", s.Job, "origin_job=job"},
		{"box_starts", s.Job, "origin_turn=''"},
		{"box_starts", s.Job, "snapshot_policy='bad'"},
		{"box_starts", s.Job, "requested_folder=folder"},
		{"box_starts", s.Job, "requested_mode=mode"},
		{"box_starts", s.Job, "requested_model=model"},
		{"box_starts", a.Job, "expected_job='" + s.Job + "'"},
		{"box_starts", a.Job, "origin_job='" + s.Job + "'"},
		{"box_starts", a.Job, "origin_turn='x'"},
		{"box_drivers", s.Job, "resume_job=NULL"},
		{"box_drivers", s.Job, "resume_turn=''"},
		{"box_drivers", s.Job, "session=NULL"},
		{"box_drivers", s.Job, "session=''"},
	} {
		_, err := f.db.DB.Exec("UPDATE "+tc.table+" SET "+tc.change+" WHERE box=? AND job=?", b.ID, tc.job)
		if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
			t.Fatalf("%s: expected CHECK failure, got %v", tc.change, err)
		}
	}
	for _, col := range []string{"expected_job", "origin_job", "resume_job"} {
		table := "box_starts"
		if col == "resume_job" {
			table = "box_drivers"
		}
		_, err := f.db.DB.Exec("UPDATE "+table+" SET "+col+"=? WHERE box=? AND job=?", z.Job, b.ID, s.Job)
		if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
			t.Fatalf("%s: expected foreign key failure, got %v", col, err)
		}
	}
	f.exec(t, "DELETE FROM boxes WHERE id=?", b.ID)
	var count int
	check(t, f.db.DB.QueryRow(`SELECT (SELECT count(*) FROM box_starts WHERE box=?1)
		+ (SELECT count(*) FROM box_drivers WHERE box=?1) + (SELECT count(*) FROM pragma_foreign_key_check)`, b.ID).Scan(&count))
	if count != 0 {
		t.Fatalf("%d rows left after box deletion", count)
	}
	f.saved(t, other, z, "started", 7)
}

func TestBoxDeletionIndexes(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	a := f.released(t, b, "create", "")
	f.hold(t, f.claude(t, b, "other", 2), "prompt", firstLine)
	f.save(t, b, resumeIntent(a, "resume", ""), 3)
	check(t, f.deleting(ctx, b))
	check(t, f.ended(ctx, f.want(t, b.ID, "deleting", 1, 1, "i"), "deleted", false))
	f.exec(t, "PRAGMA analysis_limit=5000")
	f.exec(t, `CREATE TEMP TRIGGER check_limit BEFORE DELETE ON boxes
		WHEN (SELECT analysis_limit FROM pragma_analysis_limit) NOT BETWEEN 1 AND 1000
		BEGIN SELECT RAISE(ABORT,'missing analysis limit'); END`)
	check(t, f.remove(ctx, f.want(t, b.ID, "deleting", 1, 0, ""), false))
	var limit int
	check(t, f.db.DB.QueryRow("PRAGMA analysis_limit").Scan(&limit))
	if limit != 5000 {
		t.Fatalf("analysis_limit after box removal = %d, want 5000", limit)
	}
	for table, indexes := range map[string][]string{
		"box_starts": {"box_expected_job", "box_origin_job", "box_resume_job", "box_request_job",
			"agent_expected_job", "agent_origin_job"},
		"box_requests": {"box_event_match"},
	} {
		rows, err := f.db.DB.Query("EXPLAIN QUERY PLAN DELETE FROM " + table + " WHERE box='b'")
		if err != nil {
			t.Fatal(err)
		}
		var plan string
		for rows.Next() {
			var a, b, c int
			var detail string
			if err := rows.Scan(&a, &b, &c, &detail); err != nil {
				t.Fatal(err)
			}
			plan += detail + "\n"
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for _, idx := range indexes {
			if !strings.Contains(plan, "INDEX "+idx+" (box=? AND ") {
				t.Errorf("missing %s in %s", idx, plan)
			}
		}
	}
}
