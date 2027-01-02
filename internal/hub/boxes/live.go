package boxes

// The live loop reads the agents of an open box, and tells what it read.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript"
)

// AgentRun is one run of a box's agent. Run is what the app has as driver.run,
// and is new for each start or resume.
type AgentRun struct{ Box, Agent, Run string }

// AgentEvents are told in order for each box, after the save, with no lock or
// transaction held. They must only queue: never wait, and never call the
// manager. A nil one isn't told.
//
// They cover open boxes only. OnChange tells of a box that opened before its
// first event, and nothing from before it closed comes later. What was read in
// between isn't told, so read records and conversations again then. Ended follows release even if a fault
// prevented the hub from reading the last of the output.
type AgentEvents struct {
	Live    func(AgentRun, adapter.Live) // one new frame, the receiver's to keep
	Ended   func(AgentRun)               // its process is gone, and no more frames will come
	Changed func(AgentRun)               // read its record again; seldom more than once a pass
	// Elsewhere says that another program has the session of a host's agent, or
	// had it and the agent gets no message yet, or with nil that neither is so.
	// Changed comes after it, and also when only the records have something new.
	Elsewhere func(AgentRun, *hub.BoxElsewhere)
	// Activity is what a new frame says the agent is doing, when it says it, or
	// what it had written as its turn ended.
	Activity func(AgentRun, adapter.Activity)
	// Recalled is told what an agent that the hub found as it is did last, from
	// the end of its session's file. Once for each, at most, and for agents of
	// different boxes at once.
	Recalled Recalled
	// Left is told what ended runs of a host agent left running, nil for none.
	// Changed comes after it. It must not wait.
	Left func(box, agent string, now *hub.LeftRunning)
}

// OnAgents sets who is told of agents. Set it once, after Attach and before any
// box call.
func (m *Manager) OnAgents(e AgentEvents) {
	m.agents = e
	if e.Recalled != nil {
		m.actions.Go(func() { m.recall(e.Recalled) })
	}
}

// Wake makes the hub look at a box's records now, after an agent's start, stop
// or message was saved. It never waits. Without it that takes up to a second.
func (m *Manager) Wake(box string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	select {
	case m.wakes[box] <- struct{}{}: // a box without a supervisor has a nil one
	default:
	}
}

// liveAgent is one agent whose process the box still holds.
type liveAgent struct {
	child
	AgentRun
	harness        string
	folder         string // the one it was started in
	session        string
	input, startup string // as saved
	mode           string // as saved with its start
	step           string // the step of its start to send it now, or ""
	writing        bool   // a write is under way
	changed        bool   // since the last pass
	stopAsked      bool   // user Stop or automatic close after an output fault
	turn           bool   // it had one open as the pass began
	unlinked       string // Antigravity's messages whose rows are to be looked for
	state          []byte // the decoder's
	models         int64  // what the hub has to ask of its models: modelsUnknown, modelsKnown, or what it uses
	limit          int64  // 0, or the hub has to ask how full its context is: another number each time
}

func (r *router) liveAgents(ctx context.Context) (all []*liveAgent, err error) {
	rows, err := r.local.db.DB.QueryContext(ctx, `SELECT s.agent,s.job,s.start_id,s.process,p.input_state,p.startup,
		CASE WHEN p.startup<>'waiting' THEN ''
			WHEN p.last_input_id=0 THEN 'first'
			WHEN NOT EXISTS (SELECT 1 FROM box_requests r WHERE r.box=s.box AND r.source='hub'
				AND `+finalStepKey+`)
			AND EXISTS (SELECT 1 FROM box_inputs i JOIN box_requests r USING(box,source,request_key)
				JOIN box_events e INDEXED BY box_event_match ON e.box=i.box AND e.instance=i.instance AND e.process=i.process AND e.matched_hub_id=r.hub_id
				WHERE (i.box,i.instance,i.process)=(s.box,s.instance,s.process) AND i.outcome='written' AND r.kind='handshake' AND r.job=s.job
				AND r.source='hub' AND r.request_key='handshake:'||s.job AND e.correlation=r.line_id
				AND e.kind='control_ok' AND e.decision='applied') THEN 'last' ELSE '' END,
		EXISTS (SELECT 1 FROM box_inputs i WHERE (i.box,i.instance,i.process)=(s.box,s.instance,s.process) AND i.outcome='pending'),
		CASE WHEN p.input_state='open' THEN 0 -- a stop closes the input as it is saved, and all the run's messages are looked through for it
			ELSE EXISTS (SELECT 1 FROM box_requests r WHERE r.box=s.box AND r.job=s.job AND r.kind='stop')
            OR EXISTS (SELECT 1 FROM box_stream_ranges f WHERE (f.box,f.instance,f.process)=(s.box,s.instance,s.process)
                AND f.kind='fault' AND f.reason GLOB 'auto:*') END,
		s.harness,coalesce(s.mode,''),coalesce(s.folder,''),coalesce(s.session,''),
		EXISTS (SELECT 1 FROM box_drivers d WHERE d.box=s.box AND d.agent=s.agent AND d.job=s.job AND d.turn IS NOT NULL),
		CASE WHEN EXISTS (SELECT 1 FROM box_stream_ranges f WHERE (f.box,f.instance,f.process)=(s.box,s.instance,s.process) AND f.kind='fault')
			THEN 0 ELSE coalesce((SELECT min(due,1)*since FROM agent_models m WHERE m.box=s.box AND m.agent=s.agent AND m.job=s.job),-1) END,
		CASE WHEN s.harness NOT `+inContext+` OR EXISTS (SELECT 1 FROM box_stream_ranges f WHERE (f.box,f.instance,f.process)=(s.box,s.instance,s.process) AND f.kind='fault')
			OR NOT json_valid(CAST(p.adapter_state AS TEXT)) THEN 0
			ELSE coalesce((SELECT coalesce(c->>'since',0)+1 FROM (SELECT CAST(p.adapter_state AS TEXT)->'$.context' AS c)
				WHERE c->>'used'>0 AND c->>'limit' IS NULL),0) END,
		`+unlinked+`,p.adapter_state
		FROM `+starts+` s JOIN box_processes p USING(box,instance,process)
		WHERE s.box=? AND s.instance=? AND s.kind='agent' AND s.outcome='started' AND p.forget_state='kept'
		ORDER BY s.process`, r.local.id, r.client.Instance())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		a := new(liveAgent)
		if err := rows.Scan(&a.Agent, &a.Run, &a.ID, &a.Process, &a.input, &a.startup, &a.step, &a.writing, &a.stopAsked, &a.harness, &a.mode, &a.folder, &a.session, &a.turn, &a.models, &a.limit, &a.unlinked, &a.state); err != nil {
			return nil, err
		}
		a.AgentRun.Box, a.child.Box, a.Instance, a.Job = r.local.id, r.local.id, r.client.Instance(), a.Run
		switch a.step {
		case "first":
			a.step = codecs[a.harness].first
		case "last":
			a.step = codecs[a.harness].last
		}
		all = append(all, a)
	}
	return all, rows.Err()
}

// liveLoop reads the agents of one opening of a box.
// atLiveCommit is where a test holds a visit that has read and not yet saved.
var atLiveCommit = func() {}

type liveLoop struct {
	*router
	m      *Manager
	own    *client.Box       // for waiting, which would hold up any other call
	last   map[string]string // each run's input and start-up, and an open turn that no frame tells of
	busy   int32             // 1 while its agents write
	news   chan error        // nil unless a wait is under way
	stuck  sync.Map          // messages whose failure is logged, by number, and looks for a row that failed
	owed   map[string]bool   // runs that may still be owed a refusal
	asked  sync.Map          // by run and kind, the change after which it was asked last
	linked sync.Map          // by run, the lines of unlinked that are looked for or need no other look
	skills sync.Map          // by run, after which change of its skills it was asked for them
	stops  map[string]*stopping
	left   map[string]leftOpen // runs whose process is gone and output isn't
	others others              // programs in the sessions of the host's agents
	ran    leftRunning         // what the host's ended processes left
	beside sync.WaitGroup
}

// live reads the agents of a box that just opened, until it closes, and returns
// why. pass is the opening's last. A wake makes it look at the records now.
func (m *Manager) live(r *router, pass outputPass, wake <-chan struct{}) error {
	ctx, cancel := context.WithCancel(r.ctx)
	x := &liveLoop{router: r, m: m, own: client.New(fmt.Sprintf("/proc/self/fd/%d", r.socket), r.client.Instance()),
		owed: make(map[string]bool), stops: make(map[string]*stopping), left: make(map[string]leftOpen)}
	defer x.beside.Wait()
	defer x.forgetLeft()
	defer x.own.Close()
	defer cancel()
	defer func() { m.busy.Add(-x.busy) }()
	r.mu.Lock()
	r.shut = cancel // a pause ends any wait
	if r.recovering != nil {
		cancel()
	}
	r.mu.Unlock()
	for {
		var busy int32
		_, done, err := r.begin(ctx, false) // whoever ends the router waits until all is told
		if err == nil {
			busy, err = x.read(ctx, &pass)
			done()
		}
		if err == nil {
			err = x.rest(ctx, pass, busy, wake)
		}
		if r.ctx.Err() != nil {
			return nil
		}
		if err != nil {
			r.pause()
			return err
		}
	}
}

// read makes one pass over all agents. busy is 1 if it saved anything.
func (x *liveLoop) read(ctx context.Context, pass *outputPass) (busy int32, err error) {
	all, err := x.liveAgents(ctx)
	if err != nil {
		return 0, err
	}
	kids, by, last := make([]child, len(all)), make(map[child]*liveAgent), make(map[string]string)
	for i, a := range all {
		kids[i], by[a.child], last[a.Run] = a.child, a, a.input+" "+a.startup
		if a.turn && codecs[a.harness].opens { // which no frame tells of
			last[a.Run] += " turn"
		}
		last[a.Run] += " " + a.unlinked // once found, its sender and its conversation hear of it
		if link := codecs[a.harness].linkPrompt; link != nil {
			link(x, ctx, a)
		}
		a.changed = x.last[a.Run] != last[a.Run]
		if _, seen := x.last[a.Run]; !seen {
			x.owed[a.Run] = true // an earlier hub may have saved a request and not answered it
		}
	}
	x.last = last
	before, tell := pass.status, x.m.agents.Activity
	models := false                            // whether an agent answered, maybe with the models it offers
	said := map[child]map[int64]adapter.Said{} // Output.Said, until it's told
	// ended tells how k's turns ended before end, so that the next one's steps come after.
	ended := func(k child, end int64) {
		for _, at := range slices.Sorted(maps.Keys(said[k])) {
			if line := transcript.FirstLine(said[k][at].Text); at < end && tell != nil && line != "" {
				tell(by[k].AgentRun, adapter.Activity{Reply: line})
				tell(by[k].AgentRun, adapter.Activity{Done: true})
			}
		}
		maps.DeleteFunc(said[k], func(at int64, _ adapter.Said) bool { return at < end })
	}
	loop := ctx // commit's own ends with the reading
	commit := func(ctx context.Context, k child, in adapter.Input, d adapter.Output, faults ...streamRange) error {
		busy = 1
		by[k].changed = by[k].changed || d.Recounted || len(d.Observations)+len(d.Faults)+len(faults) > 0
		for _, o := range d.Observations {
			x.owed[by[k].Run] = x.owed[by[k].Run] || o.Kind == "permission"
			models = models || o.Kind == "control" || o.Kind == "models"
		}
		atLiveCommit()
		err := x.local.commitOutput(ctx, k, in, d, faults...)
		if err == nil {
			ended(k, math.MaxInt64)
			said[k] = d.Said
			x.loginRefused(loop, by[k], d.Observations)
		}
		return err
	}
	*pass, err = x.readBox(ctx, kids, *pass, commit, func(k child, l adapter.Live) {
		x.m.convs.live(by[k].AgentRun, l) // before Changed
		if ended(k, l.End); tell != nil {
			if a := codecs[by[k].harness].doing(l, by[k].folder); a != (adapter.Activity{}) {
				tell(by[k].AgentRun, a)
			}
		}
		if x.m.agents.Live != nil {
			x.m.agents.Live(by[k].AgentRun, l)
		}
	})
	for k := range said {
		ended(k, math.MaxInt64)
	}
	if models {
		x.beside.Go(x.m.modelsChanged) // the loop mustn't wait for who is told
	}
	if pass.blocked {
		err = refuse(pass.Stalled[0], "its unread output blocks the box", errReleaseWaiting)
	}
	if e, ok := errors.AsType[*notOpen](err); ok && by[e.child] != nil {
		e.Agent = by[e.child].Agent // for the log
	}
	// Once more as an agent has ended, before it's let go.
	if time.Since(x.others.looked) >= lookEvery || slices.ContainsFunc(all, func(a *liveAgent) bool {
		p := pass.status[a.child]
		return p.Exit != nil || p.ExitUnknown
	}) {
		x.lookElsewhere(ctx, all)
	}
	for _, a := range all {
		if err == nil {
			// One agent's failure isn't the others'.
			what := "tend"
			e := x.tend(ctx, a, before[a.child], *pass)
			if _, release := errors.AsType[releaseFailed](e); release {
				what = "release"
			}
			switch {
			case e == nil:
				x.failing.Delete(agentFailure{a.child, what})
			case !x.setAside(ctx, a.child, what, e):
				err = e
			}
		}
		if a.changed {
			x.m.convs.changed(a.AgentRun)
			if x.m.agents.Changed != nil {
				x.m.agents.Changed(a.AgentRun)
			}
		}
	}
	x.lookLeft(ctx)
	if err == nil {
		err = x.finishReleases(ctx)
	}
	if err == nil {
		err = x.deliver(ctx, all) // once for each agent, and only now that its closed input is known
	}
	return busy, err
}

// deliver sends each agent its oldest held message, once it can take one. What
// the pass read may have made room, so it's judged after each. A message that
// can't go yet, or whose turn is taken, stays held for the next pass. So does
// every one for an agent whose session is another program's too.
func (x *liveLoop) deliver(ctx context.Context, all []*liveAgent) error {
	db := records{x.local.db}
	if err := db.dropHolds(ctx, x.local.id); err != nil {
		return err
	}
	heads, err := db.holdHeads(ctx, box{ID: x.local.id, Instance: x.client.Instance()})
	if len(heads) > 0 {
		// An older hub can still withdraw holds left by a newer one.
		hidden := map[string]bool{}
		for _, a := range all {
			if !codecs[a.harness].offered {
				hidden[a.Run] = true
			}
		}
		heads = slices.DeleteFunc(heads, func(w input) bool { return hidden[w.Job] })
		if len(heads) > 0 {
			x.lookElsewhere(ctx, all)
		}
	}
	of := map[string]string{}
	for _, a := range all {
		of[a.Run] = a.harness
	}
	for _, w := range heads {
		if x.others.of[w.Job].holds() {
			continue
		}
		if turnsDown := codecs[of[w.Job]].turnsDown; turnsDown != nil {
			reason, err := turnsDown(ctx, x.local.db.DB, &w)
			if err == nil && reason != "" {
				if err = db.discardHeld(ctx, w, reason); err == nil {
					x.m.Wake(x.local.id) // for the next one
					continue
				}
			}
			if err != nil {
				return err
			}
		}
		h := codecs[of[w.Job]]
		x.beside.Go(func() { // an agent that doesn't read mustn't hold up the others
			if h.setModel != nil {
				ready, err := x.tellModel(ctx, w)
				if err != nil && ctx.Err() == nil && !errors.Is(err, context.Canceled) {
					log.Printf("box %s: agent %s: not told its model: %v", w.Box, w.Job, err)
				}
				if err != nil || !ready {
					return
				}
			}
			var eligible eligibility
			if h.liveEligibility != nil {
				eligible = h.liveEligibility(x, w.Job)
			}
			sent, err := x.dispatchPrompt(ctx, w, eligible)
			switch {
			case ctx.Err() != nil:
			case err == nil && sent.Outcome != "":
				x.m.Wake(x.local.id) // for the next one
			case err != nil:
				if _, logged := x.stuck.LoadOrStore(w.HubID, true); !logged {
					log.Printf("box %s: message %d to %s not sent: %v", w.Box, w.HubID, w.Job, err)
				}
			}
		})
	}
	return err
}

// tend does what a pass showed of one agent.
func (x *liveLoop) tend(ctx context.Context, a *liveAgent, was wire.Process, pass outputPass) error {
	p, held := pass.status[a.child]
	if !held {
		return nil // it was released since the pass began
	}
	exited := p.Exit != nil || p.ExitUnknown
	a.changed = a.changed || exited && was.Exit == nil && !was.ExitUnknown
	// This pass can have committed the cutoff after liveAgents ran.
	if pass.seen[a.child].automatic && a.input == "open" {
		a.input, a.changed, a.stopAsked = "closing", true, true
	}
	if a.input == "open" && p.Stopped && !exited {
		if err := x.local.db.Tx(ctx, func(c *sql.Conn) error { return markClosing(ctx, c, a.child) }); err != nil {
			return err
		}
		a.input = "closing"
	}
	// The next step can say what the agent may do, and is this version's.
	if a.step != "" && a.input == "open" && !exited && !keepsTo(a.harness, a.mode) {
		log.Printf("box %s: agent %s not started: mode %q isn't known", x.local.id, a.Agent, a.mode)
		if err := (records{x.local.db}).refuseMode(ctx, a.child); err != nil {
			return err
		}
		a.input, a.changed = "closing", true
	}
	// A write an earlier hub left goes before a refusal the agent is owed: part of
	// it may be in the pipe, and a process has one open write at a time. The pass
	// after it settles refuses. One the box never got is a held message again, and
	// that and the refusal then go in either order.
	if x.owed[a.Run] && a.input == "open" && !exited && !a.writing {
		if err := x.refuseOwed(ctx, a); err != nil {
			return err
		}
	}
	if a.input == "open" && a.startup == "ready" && !exited && !a.writing {
		if a.models != modelsKnown {
			if err := x.askModels(ctx, a); err != nil {
				return err
			}
		}
		if a.limit != 0 && x.toAsk(a, "context", a.limit) {
			x.askBeside(ctx, a, "context", a.limit)
		}
	}
	if idle := codecs[a.harness].onIdle; idle != nil && a.input == "open" && a.startup == "ready" && !exited && !a.writing {
		idle(x, a)
	}
	if a.writing && !x.tended(a.Process) { // by an earlier hub
		x.beside.Go(func() {
			if x.settle(ctx, a.child) == nil && ctx.Err() == nil {
				x.m.Wake(x.local.id)
			}
		})
	}
	if a.stopAsked {
		x.end(ctx, a)
	}
	switch got := pass.seen[a.child]; {
	case a.input == "closing" && !a.writing:
		return x.recoverClose(ctx, a.child) // the next pass finds it changed
	case a.step != "" && a.input == "open" && !exited:
		x.beside.Go(func() { // an agent that doesn't read mustn't hold up the others
			// It sends each only once, however often it's called. Faulted output refuses it for good.
			_, err := codecs[a.harness].step(x.router, ctx, a.child, a.step)
			if err == nil && ctx.Err() == nil { // else the next pass can wait
				x.m.Wake(x.local.id)
			}
		})
	// With both ended nothing more can come. Else it is waited for a while.
	case exited && (got.Capped || got.Stdout.EOF && got.Stderr.EOF || x.readToItsEnd(a, p, got)):
		pass.cut = x.left[a.Run].cut
		// What can't be read, or is still open, is given up and recorded as a loss.
		err := x.release(ctx, a.child, pass, true)
		if err == errReleaseWaiting || err == errStale {
			return nil
		}
		if a.changed = true; err == nil {
			x.m.convs.ended(a.AgentRun)
			if x.m.agents.Ended != nil {
				x.m.agents.Ended(a.AgentRun)
			}
		}
		if err != nil {
			return releaseFailed{err}
		}
		return nil
	}
	return nil
}

// tended says that a call has an agent's write in hand, or waits to.
func (r *router) tended(process int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.writers[process] != nil
}

// settle asks the box about an agent's open write, for as long as it takes.
func (x *liveLoop) settle(ctx context.Context, k child) error {
	open, err := records{x.local.db}.inputs(ctx, " WHERE r.box=? AND r.job=? AND i.outcome='pending'", k.Box, k.Job)
	for _, w := range open { // at most one
		err = x.recoverInput(ctx, w)
	}
	return err
}

// refuseOwed starts the next refusal an agent is owed, beside the loop, since
// an agent that doesn't read mustn't hold up the others. Its write wakes the
// loop, which then looks for another.
func (x *liveLoop) refuseOwed(ctx context.Context, a *liveAgent) error {
	p, ok, err := records{x.local.db}.owedRefusal(ctx, a.child)
	if !ok {
		if err == nil {
			delete(x.owed, a.Run)
		}
		return err
	}
	k := a.child
	x.beside.Go(func() {
		err := x.refusePermission(ctx, k, p)
		// The agent ended meanwhile, or the records changed: the next pass looks again.
		if ctx.Err() != nil || errors.Is(err, errStale) || errors.Is(err, sql.ErrNoRows) {
			return
		}
		if err != nil {
			log.Printf("box %s: agent %s: permission not refused: %v", k.Box, a.Agent, err)
			return
		}
		x.m.Wake(k.Box)
	})
	return nil
}

// rest leaves the database to others for a moment, and then waits for news
// unless the pass left something unread.
func (x *liveLoop) rest(ctx context.Context, pass outputPass, busy int32, wake <-chan struct{}) error {
	boxes := x.m.busy.Add(busy - x.busy)
	x.busy = busy
	select {
	case <-time.After(max(50*time.Millisecond, time.Duration(boxes)*20*time.Millisecond)):
	case <-ctx.Done():
	}
	if pass.More || ctx.Err() != nil {
		return ctx.Err()
	}
	if x.news == nil {
		news := make(chan error, 1)
		x.news = news
		x.beside.Go(func() {
			call, done, err := x.begin(ctx, false)
			if err == nil {
				defer done()
				call, stop := context.WithTimeout(call, callTimeout)
				defer stop()
				_, err = x.own.Watch(call, pass.Counter, time.Second)
			}
			news <- err
		})
	}
	select {
	case err := <-x.news:
		x.news = nil
		return err
	case <-wake: // the wait goes on
	case <-ctx.Done():
	}
	return ctx.Err()
}

// leftOpen is how far an ended process's output is read before it is waited for
// no longer.
type leftOpen struct {
	since    time.Time // the process was found gone
	out, err int64     // where its output had come then, and once marked, how far to read
	marked   bool
	cut      bool // the wait was given up, so output may be missing
}

// mostPiped is the most a pipe holds, unless root has raised the limit.
const mostPiped = 1 << 20

// readLimit ends that wait, from when the process was found gone. The end can't
// be marked while the stream is paused at its own limit, or while the box reads
// full, which is about the space all its processes share: a neighbour that writes
// on keeps it so.
var readLimit = 30 * time.Second

// readToItsEnd is whether an ended process's open output has been waited for
// long enough, and all that will be read of it is. That is stopGrace: for
// something it left behind to close it, such as a command in a group of its own,
// which may stay for ever. Then what has come is read, and what comes later
// isn't the agent's. A stream that can't be read, as after a fault, is read no
// further.
func (x *liveLoop) readToItsEnd(a *liveAgent, p wire.Process, got readProgress) bool {
	was, ok := x.left[a.Run]
	if !ok {
		x.left[a.Run] = leftOpen{since: time.Now(), out: p.Stdout.End, err: p.Stderr.End}
		return false
	}
	if !was.marked {
		// What the process wrote last is in the box by now, unless the box stopped
		// reading, and then no more than a pipe's worth was still to come.
		upTo := func(then int64, now wire.Stream, read streamProgress) (int64, bool) {
			if now.End-then >= mostPiped {
				return then + mostPiped, true
			}
			return now.End, !now.Full && !now.Paused || read.Stalled
		}
		out, readOut := upTo(was.out, p.Stdout, got.Stdout)
		diag, readDiag := upTo(was.err, p.Stderr, got.Stderr)
		waited, known := time.Since(was.since), readOut && readDiag
		if waited < stopGrace || !known && waited < readLimit {
			return false
		}
		// Without a known end, what the box holds by now is still read.
		was = leftOpen{since: was.since, out: out, err: diag, marked: true, cut: !known}
		x.left[a.Run] = was
	}
	return (got.Stdout.Stalled || got.Stdout.End >= was.out) && (got.Stderr.Stalled || got.Stderr.End >= was.err)
}
