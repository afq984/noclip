package boxes

import (
	"database/sql"
	"errors"
	"math"
	"strings"
	"testing"
)

func agentIntent(key, agent, session string) startIntent {
	return startIntent{Source: "device", Key: key, Kind: "agent", Agent: agent, Harness: "codex", RequestedSession: session}
}

func helperIntent(key string) startIntent {
	return startIntent{Source: "device", Key: key, Kind: "login", Harness: "codex"}
}

func TestClaudeStartChoices(t *testing.T) {
	for _, tc := range []struct {
		op, policy string
	}{{"create", "default"}, {"attach", "off"}} {
		t.Run(tc.op+"/"+tc.policy, func(t *testing.T) {
			f, ctx := newFixture(t), t.Context()
			b := f.live(t, "instance")
			i := startIntent{Source: "device", Key: "key", Kind: "agent", Harness: "claude",
				Agent: "a", Operation: tc.op}
			if tc.op != "create" {
				i.RequestedSession = "external"
				i.Requested = startChoices{Folder: "work", Mode: "default", Model: "preferred"}
				i.AcceptIncompleteScan = true
			}
			s := f.plan(t, b, i, 1)
			if s.Session != i.RequestedSession || s.Resolved != (startChoices{}) {
				t.Fatalf("unexpected resolution before launch: %+v", s)
			}
			if tc.op == "create" {
				s.Session = "generated"
			}
			s.Resolved = startChoices{Folder: "/home/work", Mode: "auto", Model: "default"}
			s.Starter, s.StockVersion, s.SnapshotPolicy = "owner", 3, tc.policy
			check(t, f.saveStart(ctx, s, s.Pending))
			f.reopen(t)
			f.saved(t, b, s, "pending", 0)
			f.wantDriver(t, s, "starting", s.Session, 0)
			if tc.op == "create" {
				var omitted bool
				check(t, f.db.DB.QueryRow(`SELECT requested_folder IS NULL AND requested_mode IS NULL
					AND requested_model IS NULL AND accept_incomplete_scan=0 FROM box_starts`).Scan(&omitted))
				if !omitted {
					t.Fatal("saved resolved choices as user input")
				}
			}
			check(t, f.settleStart(ctx, s.startKey, "notStarted", 0))
			f.reopen(t)
			f.saved(t, b, s, "notStarted", 0)

			// Compare with the slot free so a pending start cannot mask a
			// changed request. Even an explicit choice of the default differs.
			changed := func(name string, q startIntent) {
				t.Helper()
				_, err := f.planStart(ctx, b, q)
				refused(t, "changed "+name, err)
			}
			q := i
			q.Requested.Folder = s.Resolved.Folder
			changed("folder", q)
			q = i
			q.Requested.Mode = s.Resolved.Mode
			changed("mode", q)
			q = i
			q.Requested.Model = s.Resolved.Model
			changed("model", q)
			if tc.op == "attach" {
				q = i
				q.AcceptIncompleteScan = false
				changed("scan", q)
				q = i
				q.RequestedSession = "other"
				changed("session", q)
				q = i
				q.Operation = "resume"
				q.ExpectedJob, q.OriginJob = s.Job, s.Job
				changed("operation", q)
			}
			check(t, f.ended(ctx, b, "exit", false))
			f.saved(t, f.want(t, b.ID, "stopped", 1, 0, ""), s, "notStarted", 0)
		})
	}
}

func TestClaudeStartGuards(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "instance")
	i := startIntent{Source: "device", Key: "key", Kind: "agent", Agent: "a", Harness: "claude"}
	for _, bad := range []struct{ op, session string }{
		{"", ""}, {"unknown", "s"}, {"create", "given"}, {"attach", ""}, {"resume", ""},
	} {
		q := i
		q.Operation, q.RequestedSession = bad.op, bad.session
		_, err := f.planStart(ctx, b, q)
		refused(t, "invalid "+bad.op+" intent", err)
	}
	i.Operation, i.RequestedSession = "attach", "given"
	s := f.plan(t, b, i, 1)
	s.Resolved = startChoices{Folder: "/work", Mode: "auto", Model: "default"}
	s.Starter, s.StockVersion, s.SnapshotPolicy = "owner", 1, "off"
	for name, edit := range map[string]func(*start){
		"redirected session":  func(p *start) { p.Session = "other" },
		"missing folder":      func(p *start) { p.Resolved.Folder = "" },
		"missing mode":        func(p *start) { p.Resolved.Mode = "" },
		"missing model":       func(p *start) { p.Resolved.Model = "" },
		"missing starter":     func(p *start) { p.Starter = "" },
		"missing version":     func(p *start) { p.StockVersion = 0 },
		"negative version":    func(p *start) { p.StockVersion = -1 },
		"wrong attach policy": func(p *start) { p.SnapshotPolicy = "default" },
		"wrong create policy": func(p *start) { p.Operation, p.RequestedSession = "create", "" },
		"no generated ID": func(p *start) {
			p.Operation, p.RequestedSession, p.Session, p.SnapshotPolicy = "create", "", "", "default"
		},
	} {
		bad := s
		edit(&bad)
		refused(t, name, f.saveStart(ctx, bad, bad.Pending))
	}
	// Failed saves spent neither the key nor the ID.
	check(t, f.saveStart(ctx, s, s.Pending))
	for _, edit := range []string{"agent=NULL", "operation=NULL", "operation='bad'", "snapshot_policy=NULL",
		"accept_incomplete_scan=NULL", "accept_incomplete_scan=2",
		"requested_folder=''", "requested_mode=''", "requested_model=''", "kind='login'", "harness='codex'"} {
		_, err := f.db.DB.Exec("UPDATE box_starts SET " + edit)
		refused(t, edit, err)
		if !strings.Contains(err.Error(), "CHECK constraint failed") {
			t.Fatalf("%s: expected CHECK failure, got %v", edit, err)
		}
	}
	f.saved(t, b, s, "pending", 0)
}

func TestClaudeHelperHasNoAgentChoices(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "instance")
	i := helperIntent("copy")
	i.Harness = "claude"
	for _, edit := range []func(*startIntent){
		func(q *startIntent) { q.Operation = "create" },
		func(q *startIntent) { q.Requested.Mode = "default" },
		func(q *startIntent) { q.AcceptIncompleteScan = true },
	} {
		bad := i
		edit(&bad)
		_, err := f.planStart(ctx, b, bad)
		refused(t, "helper with choices", err)
	}
	s := f.plan(t, b, i, 1)
	for field, set := range map[string]func(*start){
		"folder":          func(p *start) { p.Resolved.Folder = "/work" },
		"mode":            func(p *start) { p.Resolved.Mode = "auto" },
		"model":           func(p *start) { p.Resolved.Model = "default" },
		"starter":         func(p *start) { p.Starter = "owner" },
		"stock version":   func(p *start) { p.StockVersion = 1 },
		"snapshot policy": func(p *start) { p.SnapshotPolicy = "off" },
	} {
		bad := s
		set(&bad)
		err := f.saveStart(ctx, bad, bad.Pending)
		if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
			t.Fatalf("helper with %s: expected CHECK failure, got %v", field, err)
		}
	}
	check(t, f.saveStart(ctx, s, s.Pending))
	// Exercise the same SQL rule for the fields rejected before planning.
	for _, edit := range []string{"operation='create'", "requested_folder='work'", "requested_mode='auto'",
		"requested_model='default'", "accept_incomplete_scan=0"} {
		_, err := f.db.DB.Exec("UPDATE box_starts SET " + edit)
		if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
			t.Fatalf("helper with %s: expected CHECK failure, got %v", edit, err)
		}
	}
	f.reopen(t)
	f.saved(t, b, s, "pending", 0)
}

func refused(t *testing.T, op string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("accepted %s", op)
	}
}

func (f *fixture) plan(t *testing.T, b box, i startIntent, id uint64) start {
	t.Helper()
	s, err := f.planStart(t.Context(), b, i)
	check(t, err)
	if s.Box != b.ID || s.Instance != b.Instance || s.Revision != b.Launch || s.ID != id ||
		s.Job == "" || s.startIntent != i || s.Outcome != "" || s.Process != 0 {
		t.Fatalf("bad start proposal %+v, want %s %s ID %d revision %d", s, b.ID, b.Instance, id, b.Launch)
	}
	return s
}

func (f *fixture) save(t *testing.T, b box, i startIntent, id uint64) start {
	t.Helper()
	s := f.plan(t, b, i, id)
	check(t, f.saveStart(t.Context(), s, s.Pending))
	return s
}

func (f *fixture) saved(t *testing.T, b box, s start, outcome string, process int) {
	t.Helper()
	s.Outcome, s.Process = outcome, process
	got, err := f.planStart(t.Context(), b, s.startIntent)
	check(t, err)
	if got != s {
		t.Fatalf("retry got %+v, want %+v", got, s)
	}
	if outcome == "pending" {
		pending, err := f.pendingStart(t.Context(), b)
		check(t, err)
		if pending != s {
			t.Fatalf("pending got %+v, want %+v", pending, s)
		}
	}
}

func (f *fixture) wantDriver(t *testing.T, s start, disposition, session string, process int) {
	t.Helper()
	got, err := f.loadDriver(t.Context(), s.Box, s.Agent)
	if err != nil {
		t.Fatalf("driver for %q on harness %q: %v", s.Agent, s.Harness, err)
	}
	want := driver{startKey: s.startKey, Agent: s.Agent, Harness: s.Harness, Session: session,
		Disposition: disposition, Process: process, ResumeJob: s.OriginJob, ResumeTurn: s.OriginTurn}
	if got != want {
		t.Fatalf("driver got %+v, want %+v", got, want)
	}
}

func (f *fixture) claim(t *testing.T, k startKey, session string) error {
	return f.db.Tx(t.Context(), func(c *sql.Conn) error { return claimSession(t.Context(), c, k, session) })
}

func (f *fixture) end(t *testing.T, k startKey) error {
	return f.db.Tx(t.Context(), func(c *sql.Conn) error { return endDriver(t.Context(), c, k) })
}

func TestStartAllocation(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "Instance")
	check(t, f.configure(ctx, b, settings("later")))
	b = f.want(t, b.ID, "running", 2, 1, b.Instance)
	intent := agentIntent("request", "one", "session")
	intent.TaskRef = "task"
	s := f.plan(t, b, intent, 1)
	wrong := s.Pending
	wrong.Instance = "instance"
	refused(t, "wrong handshake", f.saveStart(ctx, s, wrong))
	wrong = s.Pending
	wrong.ID++
	refused(t, "wrong callback ID", f.saveStart(ctx, s, wrong))
	bad := s
	bad.ID++
	refused(t, "skipped ID", f.saveStart(ctx, bad, bad.Pending))
	bad = s
	bad.Revision = b.Desired
	refused(t, "pending settings", f.saveStart(ctx, bad, bad.Pending))
	check(t, f.saveStart(ctx, s, s.Pending))
	f.reopen(t)
	f.saved(t, b, s, "pending", 0)
	f.wantDriver(t, s, "starting", "session", 0)
	if _, err := f.planStart(ctx, b, helperIntent("copy")); err == nil {
		t.Fatal("helper overtook pending start")
	}
	for _, edit := range []func(*startIntent){
		func(i *startIntent) { i.Agent = "other" },
		func(i *startIntent) { i.RequestedSession = "other" },
		func(i *startIntent) { i.Harness = "agy" },
		func(i *startIntent) { i.TaskRef = "other" },
		func(i *startIntent) { *i = helperIntent(i.Key) },
	} {
		i := intent
		edit(&i)
		_, err := f.planStart(ctx, b, i)
		refused(t, "changed request", err)
	}
	for _, result := range []struct {
		outcome string
		p       int
	}{{"pending", 0}, {"", 0}, {"started", 0}, {"started", -1}, {"notStarted", 7}, {"unknown", 7}} {
		refused(t, "invalid result", f.settleStart(ctx, s.startKey, result.outcome, result.p))
	}
	check(t, f.settleStart(ctx, s.startKey, "started", 7))
	f.reopen(t)
	f.saved(t, b, s, "started", 7)
	f.wantDriver(t, s, "live", "session", 7)
	if _, err := f.pendingStart(ctx, b); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("settled start still pending: %v", err)
	}
	var zero bool
	check(t, f.db.DB.QueryRow(`SELECT last_input_id=0 AND stdout_consumed=0 AND stderr_consumed=0
		AND input_state='open' AND exit_code IS NULL AND exit_unknown=0 AND forget_state='kept'
		FROM box_processes WHERE box=? AND instance=? AND process=7`, b.ID, b.Instance).Scan(&zero))
	if !zero {
		t.Fatal("dirty process")
	}
	helper := helperIntent(intent.Key)
	helper.Source = "another"
	h := f.save(t, b, helper, 2)
	f.reopen(t)
	f.saved(t, b, h, "pending", 0)
	wrongJob := h.startKey
	wrongJob.Job = s.Job
	refused(t, "wrong helper job", f.settleStart(ctx, wrongJob, "started", 8))
	refused(t, "duplicate process", f.settleStart(ctx, h.startKey, "started", 7))
	f.saved(t, b, h, "pending", 0)
	check(t, f.settleStart(ctx, h.startKey, "started", 8))
	f.saved(t, b, h, "started", 8)
	var drivers, children int
	check(t, f.db.DB.QueryRow("SELECT (SELECT count(*) FROM box_drivers),count(*) FROM box_processes").Scan(&drivers, &children))
	if drivers != 1 || children != 2 {
		t.Fatalf("helper left %d drivers and %d children", drivers, children)
	}
	f.plan(t, b, helperIntent("next"), 3)
}

func TestStartAddressable(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	for _, i := range []startIntent{agentIntent("k", "A-1_b", ""),
		{Source: "device", Key: "k", Kind: "agent", Agent: "A-1_b", Harness: "claude", Operation: "create"}} {
		s := f.plan(t, b, i, 1)
		if i.Operation == "create" {
			s.Session, s.Starter, s.StockVersion, s.SnapshotPolicy = "new", "owner", 1, "default"
			s.Resolved = startChoices{Folder: "/work", Mode: "auto", Model: "default"}
		}
		for _, name := range []string{"owner", "a.b", "other:bob", "other/bob", "a\nb"} {
			s.Agent = name
			refused(t, name, f.saveStart(ctx, s, s.Pending))
			f.plan(t, b, i, 1)
		}
	}
	f.save(t, b, agentIntent("k", "A-1_b", ""), 1)
}

func TestStartLimits(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	for _, edit := range []func(*startIntent){
		func(i *startIntent) { i.Source = "" },
		func(i *startIntent) { i.Key = "" },
		func(i *startIntent) { *i = helperIntent("k"); i.Kind = "" },
		func(i *startIntent) { i.Agent = "" },
		func(i *startIntent) { i.Harness = "" },
		func(i *startIntent) { i.Kind = "login" },
		func(i *startIntent) { *i = helperIntent("k"); i.Harness = "" },
		func(i *startIntent) { *i = helperIntent("k"); i.RequestedSession = "s" },
	} {
		i := agentIntent("k", "a", "")
		edit(&i)
		_, err := f.planStart(ctx, b, i)
		refused(t, "invalid intent", err)
	}
	f.exec(t, "UPDATE box_instances SET last_start_id=?", math.MaxInt64-1)
	s := f.plan(t, b, helperIntent("last"), math.MaxInt64)
	for _, id := range []uint64{0, math.MaxInt64 + 1} {
		bad := s
		bad.ID = id
		if !errors.Is(f.saveStart(ctx, bad, bad.Pending), errStale) {
			t.Fatalf("unchecked ID %d", id)
		}
	}
	check(t, f.saveStart(ctx, s, s.Pending))
	check(t, f.settleStart(ctx, s.startKey, "notStarted", 0))
	f.reopen(t)
	f.saved(t, b, s, "notStarted", 0)
	refused(t, "overwritten helper result", f.settleStart(ctx, s.startKey, "unknown", 0))
	_, err := f.planStart(ctx, b, helperIntent("wrap"))
	refused(t, "wrapped start ID", err)
}

func TestStartScopes(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	a, b := f.live(t, "same"), f.live(t, "same")
	intent := agentIntent("same", "one", "session")
	s := f.save(t, a, intent, 1)
	other := f.plan(t, b, intent, 1)
	other.Job = s.Job
	check(t, f.saveStart(ctx, other, other.Pending))
	for _, edit := range []func(*startKey){
		func(k *startKey) { k.Instance = "Same" },
		func(k *startKey) { k.ID++ },
		func(k *startKey) { k.Job = "different" },
	} {
		k := s.startKey
		edit(&k)
		refused(t, "wrong start", f.settleStart(ctx, k, "notStarted", 0))
	}
	check(t, f.settleStart(ctx, s.startKey, "started", 3))
	f.saved(t, a, s, "started", 3)
	f.saved(t, b, other, "pending", 0)
	f.wantDriver(t, other, "starting", "session", 0)
	check(t, f.settleStart(ctx, other.startKey, "started", 3))
	f.exec(t, "UPDATE box_processes SET exit_code=0,stdout_eof=1,stderr_eof=1,forget_state='pending' WHERE box=?", a.ID)
	wrong := s.startKey
	wrong.Instance = "other"
	refused(t, "wrong instance exit", f.end(t, wrong))
	wrong = s.startKey
	wrong.ID++
	refused(t, "wrong start exit", f.end(t, wrong))
	check(t, f.end(t, s.startKey))
	f.wantDriver(t, s, "ended", "session", 3)
	f.wantDriver(t, other, "live", "session", 3)
	refused(t, "foreign exit", f.end(t, other.startKey))
}

func TestStartInterruption(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	s := f.plan(t, b, agentIntent("a", "one", "session"), 1)
	for _, op := range []string{"UPDATE ON box_instances", "INSERT ON box_starts", "INSERT ON box_drivers"} {
		f.exec(t, "CREATE TRIGGER interrupt BEFORE "+op+" BEGIN SELECT RAISE(IGNORE); END")
		refused(t, op, f.saveStart(ctx, s, s.Pending))
		f.exec(t, "DROP TRIGGER interrupt")
		f.plan(t, b, s.startIntent, 1)
	}
	check(t, f.saveStart(ctx, s, s.Pending))
	for _, op := range []string{"UPDATE ON box_starts", "INSERT ON box_processes", "UPDATE ON box_drivers"} {
		f.exec(t, "CREATE TRIGGER interrupt BEFORE "+op+" BEGIN SELECT RAISE(IGNORE); END")
		refused(t, op, f.settleStart(ctx, s.startKey, "started", 1))
		f.exec(t, "DROP TRIGGER interrupt")
		f.saved(t, b, s, "pending", 0)
		f.wantDriver(t, s, "starting", "session", 0)
	}
	check(t, f.settleStart(ctx, s.startKey, "started", 1))
	f.wantDriver(t, s, "live", "session", 1)
}

func TestDriverHarnessFromStart(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	// Make the stored harness distinguishable from the argument to save.
	f.exec(t, `CREATE TRIGGER distinguish AFTER INSERT ON box_starts BEGIN
		UPDATE box_starts SET harness=CASE NEW.request_key WHEN 'first' THEN 'agy' ELSE 'codex' END
		WHERE box=NEW.box AND job=NEW.job; END`)
	s := f.save(t, b, agentIntent("first", "one", "s"), 1)
	s.Harness = "agy"
	f.saved(t, b, s, "pending", 0)
	f.wantDriver(t, s, "starting", "s", 0)
	check(t, f.settleStart(ctx, s.startKey, "notStarted", 0))
	f.wantDriver(t, s, "ended", "s", 0)
	i := agentIntent("next", "two", "s")
	i.Harness = "agy"
	next := f.save(t, b, i, 2)
	next.Harness = "codex"
	f.saved(t, b, next, "pending", 0)
	f.wantDriver(t, next, "starting", "s", 0)
	// The foreign key alone cannot prevent a corrupt reservation from
	// being promoted to live with the wrong harness.
	f.exec(t, "UPDATE box_drivers SET harness='wrong' WHERE agent='two'")
	refused(t, "wrong driver harness", f.settleStart(ctx, next.startKey, "started", 1))
	f.saved(t, b, next, "pending", 0)
	f.exec(t, "UPDATE box_drivers SET harness=?,disposition='ended' WHERE agent='two'", next.Harness)
	refused(t, "ended driver", f.settleStart(ctx, next.startKey, "started", 1))
	f.exec(t, "UPDATE box_drivers SET disposition='starting' WHERE agent='two'")
	check(t, f.settleStart(ctx, next.startKey, "started", 1))
	f.wantDriver(t, next, "live", "s", 1)
}

func TestDriverReservation(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	s := f.save(t, b, agentIntent("first", "one", "s"), 1)
	refused(t, "early session", f.claim(t, s.startKey, "s"))
	refused(t, "early release", f.end(t, s.startKey))
	check(t, f.settleStart(ctx, s.startKey, "started", 1))
	for _, i := range []startIntent{agentIntent("take", "two", "s"), agentIntent("replace", "one", "other")} {
		next := f.plan(t, b, i, 2)
		refused(t, "live driver conflict", f.saveStart(ctx, next, next.Pending))
		f.wantDriver(t, s, "live", "s", 1)
	}
	i := agentIntent("different", "two", "s")
	i.Harness = "agy"
	h := f.save(t, b, i, 2)
	check(t, f.settleStart(ctx, h.startKey, "notStarted", 0))
	f.wantDriver(t, h, "ended", "s", 0)
	// The other harness can reclaim this session despite the live first job.
	i.Agent, i.Key = "three", "retry"
	retry := f.save(t, b, i, 3)
	check(t, f.settleStart(ctx, retry.startKey, "unknown", 0))
	f.reopen(t)
	f.saved(t, b, retry, "unknown", 0)
	f.wantDriver(t, retry, "unknown", "s", 0)
	refused(t, "release in doubt", f.end(t, retry.startKey))
	refused(t, "late definite answer", f.settleStart(ctx, retry.startKey, "notStarted", 0))
	i.Agent, i.Key = "four", "again"
	conflict := f.plan(t, b, i, 4)
	refused(t, "session in doubt", f.saveStart(ctx, conflict, conflict.Pending))
	conflict = f.plan(t, b, agentIntent("takeover", "three", "other"), 4)
	refused(t, "agent in doubt", f.saveStart(ctx, conflict, conflict.Pending))
	f.exec(t, `UPDATE box_processes SET exit_code=0,stdout_eof=1,stderr_eof=1,forget_state='pending' WHERE process=1`)
	f.exec(t, `UPDATE box_drivers SET turn='old' WHERE agent='one'`)
	check(t, f.end(t, s.startKey))
	refused(t, "duplicate release", f.end(t, s.startKey))
	for _, spent := range []string{"one", "two"} {
		attempt := f.plan(t, b, agentIntent("take", spent, "s"), 4)
		refused(t, "reuse of "+spent, f.saveStart(ctx, attempt, attempt.Pending))
	}
	other := f.save(t, b, agentIntent("take", "five", "s"), 4)
	check(t, f.settleStart(ctx, other.startKey, "started", 2))
	f.wantDriver(t, other, "live", "s", 2)
	refused(t, "late release", f.end(t, s.startKey))
	f.wantDriver(t, other, "live", "s", 2)
}

func TestDriverLearnedSession(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	a := f.save(t, b, agentIntent("a", "one", ""), 1)
	check(t, f.settleStart(ctx, a.startKey, "started", 1))
	z := f.save(t, b, agentIntent("b", "two", ""), 2)
	check(t, f.settleStart(ctx, z.startKey, "started", 2))
	bad := a.startKey
	bad.Instance = "other"
	refused(t, "wrong instance session", f.claim(t, bad, "s"))
	bad = a.startKey
	bad.ID++
	refused(t, "wrong start session", f.claim(t, bad, "s"))
	refused(t, "empty session", f.claim(t, a.startKey, ""))
	check(t, f.claim(t, a.startKey, "s"))
	f.reopen(t)
	check(t, f.claim(t, a.startKey, "s"))
	refused(t, "session change", f.claim(t, a.startKey, "another"))
	refused(t, "duplicate session", f.claim(t, z.startKey, "s"))
	f.wantDriver(t, a, "live", "s", 1)
	f.wantDriver(t, z, "live", "", 2)
	f.saved(t, b, a, "started", 1)
	reserved := f.save(t, b, agentIntent("c", "three", "reserved"), 3)
	refused(t, "starting session", f.claim(t, z.startKey, "reserved"))
	check(t, f.settleStart(ctx, reserved.startKey, "notStarted", 0))
	f.exec(t, "UPDATE box_processes SET exit_unknown=1 WHERE process=1")
	refused(t, "unconfirmed exit", f.end(t, a.startKey))
	f.exec(t, "UPDATE box_processes SET exit_unknown=0,exit_code=1,stdout_eof=1,stderr_eof=1,forget_state='pending' WHERE process=1")
	check(t, f.end(t, a.startKey))
	check(t, f.claim(t, z.startKey, "s"))
	f.wantDriver(t, z, "live", "s", 2)
}

func TestStartLifecycle(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "old")
	stale := f.plan(t, b, helperIntent("delayed"), 1)
	check(t, f.stopping(ctx, b))
	refused(t, "save while stopping", f.saveStart(ctx, stale, stale.Pending))
	_, err := f.planStart(ctx, b, helperIntent("new"))
	refused(t, "plan while stopping", err)
	b = f.want(t, b.ID, "stopping", 1, 1, "old")
	check(t, f.ended(ctx, b, "stop", false))
	b = f.want(t, b.ID, "stopped", 1, 0, "")
	check(t, f.starting(ctx, b))
	check(t, f.running(ctx, f.want(t, b.ID, "starting", 1, 1, ""), "current", 1))
	b = f.want(t, b.ID, "running", 1, 1, "current")
	refused(t, "save to retired instance", f.saveStart(ctx, stale, stale.Pending))
	s := f.save(t, b, agentIntent("first", "one", "s"), 1)
	check(t, f.ended(ctx, b, "replacement", true))
	check(t, f.running(ctx, f.want(t, b.ID, "starting", 1, 1, ""), "new", 1))
	f.reopen(t)
	next := f.want(t, b.ID, "running", 1, 1, "new")
	f.saved(t, next, s, "unknown", 0)
	f.wantDriver(t, s, "unknown", "s", 0)
	try := f.plan(t, next, agentIntent("another", "two", "s"), 1)
	refused(t, "retired driver in doubt", f.saveStart(ctx, try, try.Pending))
	check(t, f.end(t, s.startKey))
	h := f.save(t, next, try.startIntent, 1)
	refused(t, "old start reply", f.settleStart(ctx, s.startKey, "started", 1))
	f.saved(t, next, h, "pending", 0)
	check(t, f.deleting(ctx, next))
	_, err = f.planStart(ctx, next, helperIntent("deleted"))
	refused(t, "plan during deletion", err)
	// In-flight replies can settle until the active instance is retired.
	check(t, f.settleStart(ctx, h.startKey, "started", 1))
	f.saved(t, next, h, "started", 1)
	_, err = f.planStart(ctx, next, helperIntent("deleted"))
	refused(t, "plan after deletion", err)
}

func TestRetiredStartReply(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "old")
	s := f.save(t, b, helperIntent("helper"), 1)
	check(t, f.ended(ctx, b, "exit", false))
	f.saved(t, b, s, "unknown", 0)
	refused(t, "retired reply", f.settleStart(ctx, s.startKey, "started", 1))
	// Isolate the instance check from the pending check with an
	// inconsistent old record. It must never bind a child.
	f.exec(t, "UPDATE box_starts SET outcome='pending'")
	if _, err := f.pendingStart(ctx, b); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("retired pending start: %v", err)
	}
	refused(t, "retired pending reply", f.settleStart(ctx, s.startKey, "started", 1))
}

func TestCompetingStarts(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	proposals := []start{f.plan(t, b, agentIntent("first", "one", "s"), 1), f.plan(t, b, helperIntent("other"), 1)}
	begin, done := make(chan struct{}), make(chan error, 2)
	for _, s := range proposals {
		go func() { <-begin; done <- f.saveStart(ctx, s, s.Pending) }()
	}
	close(begin)
	a, z := <-done, <-done
	if a != nil {
		a, z = z, a
	}
	if a != nil || !errors.Is(z, errStale) {
		t.Fatalf("start race: %v, %v", a, z)
	}
	winner, err := f.pendingStart(ctx, b)
	check(t, err)
	for _, s := range proposals {
		if winner.Job == s.Job {
			f.saved(t, b, s, "pending", 0)
		} else {
			refused(t, "lost allocation", f.settleStart(ctx, s.startKey, "started", 1))
		}
	}
	check(t, f.settleStart(ctx, winner.startKey, "notStarted", 0))
	f.plan(t, b, helperIntent("next"), 2)
}
