package boxes

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

func TestSessionMove(t *testing.T) {
	for _, code := range []string{"reset", "session_change"} {
		t.Run(code, func(t *testing.T) {
			f, ctx := newFixture(t), t.Context()
			b, other := f.live(t, "i"), f.live(t, "i")
			target := f.released(t, b, "create", "turn")
			moving := f.claude(t, b, "b", 2)
			// Same job and process numbers in another box must not block it.
			foreign := f.released(t, other, "create", "turn")
			f.claude(t, other, "b", 2)
			resume := f.plan(t, b, resumeIntent(target, "resume", "turn"), 3)
			attach := resume
			attach.startIntent = startIntent{Kind: "agent", Harness: "claude", Agent: "c",
				Source: "device", Key: "attach", Operation: "attach", RequestedSession: target.Session}
			attach.SnapshotPolicy = "off"

			// A move can commit between a clean scan and the save callback.
			check(t, f.observe(ctx, moving, checkpoint{}, prefix{}, prefix{}, decoder{}, streamRange{Stream: "stdout", Code: code}))
			f.reopen(t)
			for _, s := range []start{resume, attach} {
				for _, accept := range []bool{false, true} {
					s.AcceptIncompleteScan = accept
					if err := f.saveStart(ctx, s, s.Pending); !errors.Is(err, errSessionMove) {
						t.Fatalf("%s with override %t: %v", s.Operation, accept, err)
					}
				}
			}
			f.saved(t, b, target, "started", 7)
			f.save(t, other, resumeIntent(foreign, "resume", "turn"), 3)
			// Uncertain drivers still block Resume. Create can go ahead.
			f.exec(t, "UPDATE box_drivers SET disposition='unknown' WHERE box=? AND job=?", b.ID, moving.Job)
			refused(t, "unknown driver", f.saveStart(ctx, resume, resume.Pending))
			fresh := f.claude(t, b, "fresh", 3)
			// Only move faults on current drivers count.
			check(t, f.observe(ctx, fresh, checkpoint{}, prefix{}, prefix{}, decoder{}, streamRange{Stream: "stdout", Code: "gap"}))
			f.exec(t, `INSERT INTO box_stream_ranges VALUES(?, 'i', 3, 'stderr', 'loss', 0, 1, ?, '')`, b.ID, code)
			f.exit(t, start{startKey: moving.startKey}, moving.Process)
			resume.ID++
			check(t, f.saveStart(ctx, resume, resume.Pending))
			check(t, f.settleStart(ctx, resume.startKey, "notStarted", 0))
			attach.Job, attach.ID = "new-job", 5
			check(t, f.saveStart(ctx, attach, attach.Pending))
		})
	}
}

func claudePeer(t *testing.T) (*Manager, *fixture, box, *net.UnixListener, *router) {
	t.Helper()
	m, f := manager(t)
	b, l := f.peer(t, m)
	f.exec(t, `UPDATE box_settings SET harnesses='["claude"]' WHERE box=?`, b.ID)
	check(t, f.configure(t.Context(), b, settings("next"))) // Only the frozen revision enables Claude.
	r := getRouter(t, m, b)
	admit(r)
	return m, f, b, l, r
}

func attachIntent() startIntent {
	return startIntent{Source: "device", Key: "external", Kind: "agent", Agent: "a", Harness: "claude",
		Operation: "attach", RequestedSession: firstLine}
}

func cleanRegistry(context.Context, *router) (holderReport, error) {
	return holderReport{Complete: true}, nil
}

// The helper checks PID identity inside the box. Model its report with
// one living process (PID 7, start 100) in the box's PID domain.
type registryEntry struct {
	session, domain string
	pid, procStart  int
}

func registry(complete bool, entries ...registryEntry) registryScan {
	return func(context.Context, *router) (holderReport, error) {
		report := holderReport{Complete: complete}
		for _, e := range entries {
			if e.domain == "box" && e.pid == 7 && e.procStart == 100 {
				report.Holders = append(report.Holders, e.session)
			}
		}
		return report, nil
	}
}

func launchClaude(ctx context.Context, r *router, i startIntent, scan registryScan) <-chan issued {
	ch := make(chan issued, 1)
	go func() {
		s, err := r.startClaude(ctx, i, scan, messaging{})
		ch <- issued{s, err}
	}()
	return ch
}

func finishClaude(t *testing.T, c net.Conn, ch <-chan issued, id uint64) (start, wire.Request) {
	t.Helper()
	var q wire.Request
	check(t, wire.Read(c, &q))
	if q.Op != "start" || q.ID != id {
		t.Fatalf("unexpected start %+v", q)
	}
	check(t, wire.Write(c, wire.Reply{Outcome: "started", Process: int(id)}))
	got := receive(t, ch)
	check(t, got.err)
	if got.Outcome != "started" || got.ID != id || got.Process != int(id) {
		t.Fatalf("start result %+v", got)
	}
	return got.start, q
}

func (f *fixture) resumeClaude(t *testing.T, b box) startIntent {
	t.Helper()
	ctx := t.Context()
	origin := f.plan(t, b, attachIntent(), 1)
	origin.Starter, origin.SnapshotPolicy, origin.StockVersion = "parent", "off", 1
	origin.Resolved = startChoices{Folder: "/work", Mode: claude.ModeNoAsk, Model: "default"}
	check(t, f.saveStart(ctx, origin, origin.Pending))
	check(t, f.settleStart(ctx, origin.startKey, "started", 1))
	f.exit(t, origin, 1)
	f.exec(t, `UPDATE box_drivers SET resume_job=job WHERE job=?`, origin.Job)
	return resumeIntent(origin, "resume", "")
}

func TestClaudeHolders(t *testing.T) {
	m, f, b, l, r := claudePeer(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	resume := f.resumeClaude(t, b)
	other := registryEntry{secondLine, "box", 7, 100}
	live := registryEntry{firstLine, "box", 7, 100}
	dead := registryEntry{firstLine, "box", 9, 100}
	reused := registryEntry{firstLine, "box", 7, 99}
	foreign := registryEntry{firstLine, "elsewhere", 7, 100}
	clear := registry(true, dead, reused, foreign, other)
	if _, _, err := r.checkClaude(ctx, resume, clear); err != nil {
		t.Fatalf("dead, reused, foreign or unrelated PID blocked Resume: %v", err)
	}
	broken := errors.New("helper failed")
	for _, i := range []startIntent{attachIntent(), resume} {
		if i.Operation == "attach" {
			i.Key, i.Agent = "new", "another"
		}
		for _, tc := range []struct {
			scan   registryScan
			accept bool
			want   error
		}{
			{registry(true, other, live), false, errSessionHeld},
			{registry(false, live), true, errSessionHeld},
			{registry(false, live), false, errSessionHeld},
			{registry(false, dead), false, errScanIncomplete},
			{func(context.Context, *router) (holderReport, error) { return holderReport{}, broken }, true, broken},
		} {
			i.AcceptIncompleteScan = tc.accept
			s, err := r.startClaude(ctx, i, tc.scan, messaging{})
			if !errors.Is(err, tc.want) || s != (start{}) {
				t.Fatalf("%s got %+v, %v, want %v", i.Operation, s, err, tc.want)
			}
		}
		_, err := r.startClaude(ctx, i, nil, messaging{})
		refused(t, "missing scan", err)
	}

	// An identical request can finish while the first scan is running.
	// Even a newly reported holder must not hide the saved operation.
	scanning, release := make(chan bool, 1), make(chan struct{})
	duplicate := launchClaude(ctx, r, resume, func(ctx context.Context, box *router) (holderReport, error) {
		scanning <- box == r && len(r.startSlot) == 0
		select {
		case <-ctx.Done():
			return holderReport{}, ctx.Err()
		case <-release:
			return registry(true, live)(ctx, box)
		}
	})
	if !receive(t, scanning) {
		t.Fatal("scan on wrong router or inside the start slot")
	}
	ch := launchClaude(ctx, r, resume, clear)
	c := startPeer(t, l, b.Instance)
	s, q := finishClaude(t, c, ch, 2)
	close(release)
	got := receive(t, duplicate)
	if got.err != nil || got.start != s {
		t.Fatalf("duplicate %+v, want %+v", got, s)
	}
	if s.Starter != "parent" || !strings.Contains(strings.Join(q.Args, " "), "parent") {
		t.Fatalf("original starter lost: %+v, %q", s, q.Args)
	}
	resume.Key = "new-key"
	if _, err := r.startClaude(ctx, resume, registry(true, live), messaging{}); !errors.Is(err, errSessionHeld) {
		t.Fatalf("new request missed later holder: %v", err)
	}
	f.saved(t, b, s, "started", 2)
	m.detach(r)
	startEOF(t, c)
}

func TestClaudeLaunch(t *testing.T) {
	for _, op := range []string{"create", "attach"} {
		t.Run(op, func(t *testing.T) {
			m, f, b, l, r := claudePeer(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			i := attachIntent()
			var scan registryScan
			want := startChoices{Folder: b.Home, Mode: claude.ModeNoAsk, Model: "default"}
			policy, model := "default", ""
			if op == "create" {
				i.Operation, i.RequestedSession = "create", ""
			} else {
				i.Requested = startChoices{Folder: "work", Mode: "default", Model: "preferred"}
				want.Folder, want.Model = b.Home+"/work", "preferred"
				policy, model = "off", "preferred"
				i.AcceptIncompleteScan = true
				scan = registry(false)
			}
			var attempts []start
			for id := uint64(1); id <= 3; id++ {
				ch := launchClaude(ctx, r, i, scan)
				c := startPeer(t, l, b.Instance)
				s, q := finishClaude(t, c, ch, id)
				if s.startIntent != i || s.Resolved != want || s.SnapshotPolicy != policy || s.Starter != "owner" || s.StockVersion != 1 ||
					s.Revision != 1 || s.Session == "" || (i.Operation != "create" && s.Session != i.RequestedSession) {
					t.Fatalf("unexpected launch record %+v", s)
				}
				if i.Operation == "create" && (len(s.Session) != 36 || s.Session[14] != '4') {
					t.Fatalf("expected generated UUID, got %q", s.Session)
				}
				cmd, err := claude.Command(b.Home, claude.Start{
					Operation: claude.Operation(i.Operation), Session: s.Session, Snapshot: claude.Snapshot(policy),
					Folder: want.Folder, Mode: claude.ModeNoAsk, Model: model,
					StockText: "Started by owner in noclip. The user may talk to you directly. " +
						"When available, use noclip-msg send to message another agent in this box.",
					Programs: launch.ProgramsDir,
				})
				check(t, err)
				if !slices.Equal(q.Args, cmd.Args) || !slices.Equal(q.Env, cmd.Env) || q.Dir != cmd.Dir {
					t.Fatalf("got %+v, want %+v", q, cmd)
				}
				attempts = append(attempts, s)
				f.exit(t, s, s.Process)
				f.exec(t, `UPDATE box_drivers SET resume_job=job WHERE job=?`, s.Job)
				m.Close()
				startEOF(t, c)
				f.reopen(t)
				m = lockRoot(t, m.runtime)
				check(t, m.Attach(f.db))
				r = getRouter(t, m, b)
				// Even before admission reopens, return the saved attempt.
				for _, saved := range attempts {
					retry, err := r.startClaude(ctx, saved.startIntent, nil, messaging{})
					check(t, err)
					if retry != saved {
						t.Fatalf("got %+v, want saved %+v", retry, saved)
					}
				}
				admit(r)
				noScan := func(context.Context, *router) (holderReport, error) {
					t.Fatal("scanned a saved key")
					return holderReport{}, nil
				}
				retry, err := r.startClaude(ctx, i, noScan, messaging{})
				check(t, err)
				if retry != s {
					t.Fatalf("changed job %+v", retry)
				}
				i.AcceptIncompleteScan = !i.AcceptIncompleteScan
				_, err = r.startClaude(ctx, i, noScan, messaging{})
				refused(t, "changed intent", err)
				i, scan = resumeIntent(s, s.Job, ""), cleanRegistry
			}
		})
	}
}

func TestClaudeMoveAfterScan(t *testing.T) {
	m, f, b, l, r := claudePeer(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	i := f.resumeClaude(t, b)
	moving := f.claude(t, b, "moving", 2)
	_, done, err := r.startTurn(ctx, false)
	check(t, err)
	done = sync.OnceFunc(done)
	defer done()
	scanned := make(chan struct{})
	ch := launchClaude(ctx, r, i, func(context.Context, *router) (holderReport, error) {
		close(scanned)
		return holderReport{Complete: true}, nil
	})
	receive(t, scanned)
	check(t, f.observe(ctx, moving, checkpoint{}, prefix{}, prefix{}, decoder{}, streamRange{Stream: "stdout", Code: "reset"}))
	done()
	c := startPeer(t, l, b.Instance)
	if got := receive(t, ch); !errors.Is(got.err, errSessionMove) || got.start != (start{}) {
		t.Fatalf("resume after reset: %+v", got)
	}
	attach := attachIntent()
	attach.Agent, attach.Key = "another", "fresh"
	for _, q := range []startIntent{i, attach} {
		for _, complete := range []bool{true, false} {
			q.AcceptIncompleteScan = !complete
			_, err := r.startClaude(ctx, q, registry(complete), messaging{})
			if !errors.Is(err, errSessionMove) {
				t.Fatalf("%s after scan (complete=%t): %v", q.Operation, complete, err)
			}
		}
	}
	old, err := r.startClaude(ctx, attachIntent(), nil, messaging{})
	check(t, err)
	if old.Job != i.OriginJob {
		t.Fatalf("lost prior job %+v", old)
	}
	f.exit(t, start{startKey: moving.startKey}, moving.Process)
	i.AcceptIncompleteScan = true
	s, _ := finishClaude(t, c, launchClaude(ctx, r, i, registry(false)), 3)
	if !s.AcceptIncompleteScan {
		t.Fatal("lost explicit acceptance")
	}
	f.saved(t, b, s, "started", 3)
	m.detach(r)
	startEOF(t, c)
}

func TestClaudeBoundaries(t *testing.T) {
	m, f, b, _, r := claudePeer(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	noScan := func(context.Context, *router) (holderReport, error) {
		t.Fatal("scanned outside the running box")
		return holderReport{}, nil
	}
	i := attachIntent()
	r.pause()
	short, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop()
	if _, err := r.startClaude(short, i, noScan, messaging{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("fresh request during recovery: %v", err)
	}
	admit(r)
	for _, bad := range []startIntent{helperIntent("helper"), agentIntent("wrong", "a", "session")} {
		if _, err := r.startClaude(ctx, bad, noScan, messaging{}); !errors.Is(err, claude.ErrStart) {
			t.Fatalf("wrong kind or harness: %v", err)
		}
	}
	blocked := func(query, restore string, args ...any) {
		t.Helper()
		f.exec(t, query)
		_, err := r.startClaude(ctx, i, noScan, messaging{})
		refused(t, query, err)
		f.exec(t, restore, args...)
	}
	blocked(`UPDATE box_settings SET harnesses='[]'`, `UPDATE box_settings SET harnesses='["claude"]' WHERE revision=1`)
	blocked(`UPDATE boxes SET runtime_dir='/other'`, `UPDATE boxes SET runtime_dir=?`, m.runtime)
	blocked(`UPDATE box_instances SET instance='other'`, `UPDATE box_instances SET instance=?`, b.Instance)
	blocked(`UPDATE boxes SET phase='stopping'`, `UPDATE boxes SET phase='running'`)
	i.Requested.Mode = "unsupported"
	_, err := r.startClaude(ctx, i, cleanRegistry, messaging{})
	if !errors.Is(err, claude.ErrStart) {
		t.Fatalf("invalid mode: %v", err)
	}
	f.plan(t, b, attachIntent(), 1)
	i = f.resumeClaude(t, b)
	for _, edit := range []string{"stock_version=3", "starter='bad/starter'"} {
		f.exec(t, "UPDATE box_starts SET "+edit)
		_, err = r.startClaude(ctx, i, cleanRegistry, messaging{})
		if !errors.Is(err, claude.ErrStart) {
			t.Fatalf("%s: %v", edit, err)
		}
		f.exec(t, "UPDATE box_starts SET stock_version=1")
	}
	started := make(chan struct{})
	ch := launchClaude(ctx, r, i, func(call context.Context, _ *router) (holderReport, error) {
		close(started)
		<-call.Done()
		return holderReport{}, call.Err()
	})
	receive(t, started)
	m.detach(r)
	refused(t, "detached scan", receive(t, ch).err)
	if ctx.Err() != nil {
		t.Fatal("scan waited for caller deadline instead of detach")
	}
}

func TestClaudeChoices(t *testing.T) {
	var last string
	for range 2 {
		s := start{startIntent: startIntent{Operation: "create", Requested: startChoices{Folder: "/project", Mode: "default"}}}
		cmd, err := claudeCommand("/home/me", &s, messaging{}, "")
		check(t, err)
		if s.Session == last || cmd.Dir != "/project" || s.Resolved.Mode != claude.ModeNoAsk || s.SnapshotPolicy != "default" {
			t.Fatalf("unexpected Create %+v after session %q", s, last)
		}
		last = s.Session
	}
	s := start{startKey: startKey{Job: "attached"}, startIntent: attachIntent(), Session: firstLine}
	s.Requested.Model = "preferred"
	_, err := claudeCommand("/home/me", &s, messaging{}, "")
	check(t, err)
	if s.SnapshotPolicy != "off" {
		t.Fatalf("unexpected Attach policy %q", s.SnapshotPolicy)
	}
	s.startIntent = resumeIntent(s, "resume", "")
	before := s
	_, err = claudeCommand("/home/me", &s, messaging{}, "")
	check(t, err)
	if s != before {
		t.Fatalf("Resume changed inherited choices from %+v to %+v", before, s)
	}
}

func TestRetiredMove(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "old")
	target := f.released(t, b, "attach", "")
	k := f.claude(t, b, "moving", 2)
	check(t, f.observe(ctx, k, checkpoint{}, prefix{}, prefix{}, decoder{}, streamRange{Stream: "stdout", Code: "reset"}))
	check(t, f.ended(ctx, b, "replacement", true))
	check(t, f.running(ctx, f.want(t, b.ID, "starting", 1, 1, ""), "new", 1))
	b = f.want(t, b.ID, "running", 1, 1, "new")
	f.claude(t, b, "one", 1)
	f.claude(t, b, "two", 2) // Reuse the suspended process number.
	f.save(t, b, resumeIntent(target, "resume", ""), 3)
}

func TestClaudeRecoveryWait(t *testing.T) {
	_, f, b, l, r := claudePeer(t)
	i := attachIntent()
	i.Operation, i.RequestedSession = "create", ""
	r.pause()
	ch := launchClaude(t.Context(), r, i, nil)
	waitingStart(t, ch)
	admit(r)
	c := startPeer(t, l, b.Instance)
	s, _ := finishClaude(t, c, ch, 1)
	r.pause()
	again, err := r.startClaude(t.Context(), i, nil, messaging{})
	check(t, err)
	if again.Job != s.Job {
		t.Fatalf("retry got %q, want %q", again.Job, s.Job)
	}
	f.saved(t, b, s, "started", 1)
	barred(t, r)
}
