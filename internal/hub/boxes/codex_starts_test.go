package boxes

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// codexStart saves a start of a Codex agent, with a thread it names or none yet.
func (f *fixture) codexStart(t *testing.T, b box, operation, thread string, id uint64) start {
	t.Helper()
	s := f.plan(t, b, startIntent{Source: "device", Key: "codex-" + thread, Kind: "agent", Agent: "x" + thread, Harness: "codex", Operation: operation,
		RequestedSession: thread, Requested: startChoices{Folder: "work", Model: "Big 1.0"}, Name: "helper"}, id)
	s.Starter, s.StockVersion, s.Resolved = "a", 2, startChoices{Folder: "/home/me/work", Mode: "default", Model: "Big 1.0"}
	check(t, f.saveStart(t.Context(), s, s.Pending))
	return s
}

// A Codex agent's start is saved whole, in two tables and one transaction, and a
// repeat finds it.
func TestCodexStart(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	s := f.codexStart(t, b, "create", "", 1)
	f.reopen(t)
	f.saved(t, b, s, "pending", 0)
	f.wantDriver(t, s, "starting", "", 0)
	check(t, f.settleStart(ctx, s.startKey, "notStarted", 0))
	for name, edit := range map[string]func(*startIntent){
		"folder":    func(i *startIntent) { i.Requested.Folder = "/home/me/work" },
		"mode":      func(i *startIntent) { i.Requested.Mode = "default" },
		"model":     func(i *startIntent) { i.Requested.Model = "" },
		"operation": func(i *startIntent) { i.Operation, i.RequestedSession = "attach", "t" },
		"harness":   func(i *startIntent) { i.Harness = "claude" },
	} {
		i := s.startIntent
		edit(&i)
		_, err := f.planStart(ctx, b, i)
		refused(t, "changed "+name, err)
	}

	a, err := readAgent(ctx, f.db, b.ID, s.Agent)
	if err != nil || a.Cwd != "~/work" || a.StartedBy != "a" || a.Name != "helper" || a.Kind != "codex" {
		t.Errorf("%+v %v", a, err)
	}

	first := s.startIntent
	if first.Message = "digest"; first.valid() {
		t.Error("takes a first message, whose line only Claude Code could read")
	}
	next := f.plan(t, b, startIntent{Source: "device", Key: "k", Kind: "agent", Agent: "y", Harness: "codex", Operation: "create"}, 2)
	next.Starter, next.StockVersion, next.Resolved = "owner", 2, s.Resolved
	f.exec(t, "CREATE TRIGGER interrupt BEFORE INSERT ON agent_starts BEGIN SELECT RAISE(IGNORE); END")
	refused(t, "a start without its details", f.saveStart(ctx, next, next.Pending))
	f.exec(t, "DROP TRIGGER interrupt")
	f.plan(t, b, next.startIntent, 2) // nothing of it was saved
}

// The thread that Codex gives a new agent is saved for its start and its claim at once.
// The agent is released with it, and can be resumed.
func TestCodexThreadLearned(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	s := f.codexStart(t, b, "create", "", 1)
	check(t, f.settleStart(ctx, s.startKey, "started", 7))
	f.exec(t, "CREATE TRIGGER skip BEFORE UPDATE OF session ON box_starts BEGIN SELECT RAISE(IGNORE); END")
	refused(t, "a claim that the start doesn't learn", f.claim(t, s.startKey, "thread"))
	f.exec(t, "DROP TRIGGER skip")
	f.wantDriver(t, s, "live", "", 7)
	check(t, f.claim(t, s.startKey, "thread"))
	f.reopen(t)
	check(t, f.claim(t, s.startKey, "thread"))
	refused(t, "another thread", f.claim(t, s.startKey, "other"))
	s.Session = "thread"
	f.saved(t, b, s, "started", 7)
	a, err := readAgent(ctx, f.db, b.ID, s.Agent)
	if err != nil || a.Conv == nil || a.Conv.Key != "codex/thread" {
		t.Errorf("%+v %v", a, err)
	}
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	f.exit(t, s, 7)
	s.OriginJob = s.Job
	f.wantDriver(t, s, "ended", "thread", 7)
	s.OriginJob = ""
	f.save(t, b, resumeIntent(s, "resume", ""), 2)
}

// The user's Codex agent gets its name from the first message after a move, and one that
// another agent started keeps its own.
func TestCodexNamedAfterMove(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	line, err := claude.PromptLine(firstLine, []claude.Block{{Text: "tidy up"}})
	check(t, err)
	names := func(k child) string {
		t.Helper()
		w := input{child: k, request: message("send/" + k.Job), inputLine: inputLine{Body: line.Bytes}}
		check(t, f.db.Tx(ctx, func(c *sql.Conn) error { return clearOrName(ctx, c, w) }))
		var name string
		check(t, f.db.DB.QueryRow("SELECT name FROM box_drivers WHERE job=?", k.Job).Scan(&name))
		return name
	}
	for i, starter := range []string{"owner", "a"} {
		thread := "thread" + starter
		s := f.codexStart(t, b, "attach", thread, uint64(i+1))
		check(t, f.settleStart(ctx, s.startKey, "started", i+1))
		f.exec(t, "UPDATE agent_starts SET starter=? WHERE job=?", starter, s.Job)
		f.exec(t, "INSERT INTO agent_moves(box,job,n,before,session,at) VALUES(?,?,1,'old',?,1)", b.ID, s.Job, thread)
		if got, want := names(child{s.startKey, i + 1}), map[string]string{"owner": "tidy up", "a": "helper"}[starter]; got != want {
			t.Errorf("started by %s: called %q, want %q", starter, got, want)
		}
	}

	// A move is its own agent's, also where a session of another harness has the same name.
	mover := f.claude(t, b, "mover", 3)
	f.exec(t, "INSERT INTO agent_moves(box,job,n,before,session,at) VALUES(?,?,1,'old','same',1)", b.ID, mover.Job)
	s := f.codexStart(t, b, "attach", "same", 4)
	check(t, f.settleStart(ctx, s.startKey, "started", 4))
	if got := names(child{s.startKey, 4}); got != "helper" {
		t.Errorf("another agent's move calls it %q", got)
	}
	f.exec(t, "UPDATE box_drivers SET session='same' WHERE agent='mover'")
	if got := names(mover); got != "tidy up" {
		t.Errorf("after its move it's called %q", got)
	}
}

// A Resume of a Codex agent replaces the run it was asked for, with what the first
// one was started with, and a failed one leaves the target.
func TestCodexResume(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	s := f.codexStart(t, b, "attach", "thread", 1)
	check(t, f.settleStart(ctx, s.startKey, "started", 7))
	f.wantDriver(t, s, "live", "thread", 7)
	f.exit(t, s, 7)
	f.exec(t, "UPDATE box_drivers SET resume_job=job,resume_turn='open'")

	i := resumeIntent(s, "resume", "open")
	i.AcceptIncompleteScan = true
	if i.valid() {
		t.Error("takes an answer about Claude Code's sessions")
	}
	i.AcceptIncompleteScan = false
	next := f.save(t, b, i, 2)
	if next.Resolved != s.Resolved || next.Starter != s.Starter || next.StockVersion != s.StockVersion || next.Session != "thread" {
		t.Errorf("lost its choices: %+v from %+v", next, s)
	}
	f.reopen(t)
	f.saved(t, b, next, "pending", 0)
	f.wantDriver(t, next, "starting", "thread", 0)
	check(t, f.settleStart(ctx, next.startKey, "notStarted", 0))
	f.wantDriver(t, next, "ended", "thread", 0)

	i.Key = "again"
	stale := f.plan(t, b, i, 3)
	refused(t, "stale latest run", f.saveStart(ctx, stale, stale.Pending))
	i.ExpectedJob, i.OriginTurn = next.Job, "other"
	stale = f.plan(t, b, i, 3)
	refused(t, "another turn", f.saveStart(ctx, stale, stale.Pending))
	i.OriginTurn = "open"
	last := f.plan(t, b, i, 3)
	last.Resolved.Model = "Bigger 1.0"
	refused(t, "another model", f.saveStart(ctx, last, last.Pending))
	last.Resolved = s.Resolved
	check(t, f.saveStart(ctx, last, last.Pending))
	f.wantDriver(t, last, "starting", "thread", 0)
}

// Reading a start with its details finds both rows by their keys.
func TestStartsStayIndexed(t *testing.T) {
	f := newFixture(t)
	for name, query := range map[string]string{
		"a start":  selectStart + " WHERE box=? AND source=? AND request_key=?",
		"a driver": "SELECT s.folder FROM box_drivers d JOIN " + starts + " s USING(box,job) WHERE d.box=? AND d.agent=?",
		"agents":   "SELECT s.folder FROM " + starts + " s JOIN box_processes p USING(box,instance,process) WHERE s.box=? AND s.instance=?",
	} {
		plan := queryPlan(t, f.db.DB, query)
		if len(plan) < 2 || strings.Contains(strings.Join(plan, "\n"), "SCAN") {
			t.Errorf("%s: %q", name, plan)
		}
	}
}
