package boxes

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// settleTimeout ends a call that can't settle before the whole attempt runs out,
// so that the attempt can name the agent.
var settleTimeout = 20 * time.Second

// openAnyway is how long a full journal may keep a box closed while its agents
// write on. Only an idle pass tells a stuck line there, and one may never come.
var openAnyway = 5 * time.Second

type recoveryWork struct {
	agents []child
	last   map[child]uint64
	calls  []func(context.Context) error
	asks   []func(context.Context) error // about a write that may stay open, to be made once
	held   int                           // ended agents whose release keeps failing, left to the live loop
}

// Only saved bindings authorize socket operations. A helper owns its
// pending input through cleanup. A held prompt has no ID to query.
func (r *router) work(ctx context.Context, b box) (recoveryWork, error) {
	w := recoveryWork{last: make(map[child]uint64)}
	rows, err := r.local.db.DB.QueryContext(ctx, `SELECT s.job,s.start_id,coalesce(s.process,0),s.revision,s.kind,
		coalesce(p.input_state,''),coalesce(p.forget_state,''),coalesce(p.last_input_id,0),
		coalesce(i.input_id,0),coalesce(q.hub_id,0),coalesce(q.source,''),coalesce(q.request_key,''),
		coalesce(q.kind,''),coalesce(q.turn,''),coalesce(q.question,'')
		FROM box_starts s LEFT JOIN box_processes p USING(box,instance,process)
		LEFT JOIN box_inputs i ON (i.box,i.instance,i.process)=(s.box,s.instance,s.process) AND i.outcome='pending'
		LEFT JOIN box_requests q ON (q.box,q.source,q.request_key)=(i.box,i.source,i.request_key) AND q.job=s.job
		WHERE s.box=? AND s.instance=? AND s.outcome IN ('pending','started') AND p.forget_state IS NOT 'forgotten'
		ORDER BY s.process`, b.ID, b.Instance)
	if err != nil {
		return w, err
	}
	defer rows.Close()
	for rows.Next() {
		var i input
		i.Box, i.Instance = b.ID, b.Instance
		var kind, state, forget string
		var revision int64
		var last uint64
		if err := rows.Scan(&i.Job, &i.ID, &i.Process, &revision, &kind, &state, &forget, &last,
			&i.InputID, &i.HubID, &i.Source, &i.Key, &i.Kind, &i.Turn, &i.Question); err != nil {
			return w, err
		}
		k := i.child
		if revision != b.Launch || k.Process != 0 && forget == "" || i.InputID != 0 && (i.InputID != last || i.HubID == 0 || forget != "kept") {
			return w, refuse(k, "its saved records don't agree", errStale)
		}
		limited := func(check string, f func(context.Context) error) func(context.Context) error {
			return func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, settleTimeout)
				defer cancel()
				return refuse(k, check, f(ctx))
			}
		}
		call := func(check string, f func(context.Context) error) { w.calls = append(w.calls, limited(check, f)) }
		switch {
		case k.Process == 0:
			call("its start isn't settled", r.queryStart)
		case kind != "agent":
			call("its helper isn't cleaned up", func(ctx context.Context) error { return r.finishHelper(ctx, k, true, nil) })
		case forget == "pending" && r.failedBefore(k, "release"):
			w.held++
		case forget == "pending":
			call("its ended process isn't released", func(ctx context.Context) error {
				err := r.release(ctx, k, outputPass{}, false)
				if err != nil && err != errReleaseWaiting && r.setAside(ctx, k, "release", err) {
					return nil
				}
				return err
			})
		default:
			w.agents = append(w.agents, k)
			w.last[k] = last
			switch {
			case i.InputID == 0:
			case i.Kind != "initialize" && state == "open":
				// An agent that doesn't read leaves a write open for as long as it
				// likes. The live loop asks about that one again. Nothing comes
				// before an Initialize, so the pipe has room for it.
				w.asks = append(w.asks, limited("its last write can't be looked up", func(ctx context.Context) error {
					return r.queryInput(ctx, i, r.client.QueryNow)
				}))
			default:
				call("its last write isn't settled", func(ctx context.Context) error { return r.recoverInput(ctx, i) })
			}
			if state == "closing" {
				call("its input isn't closed", func(ctx context.Context) error { return r.recoverClose(ctx, k) })
			}
		}
	}
	return w, rows.Err()
}

func caughtUp(got streamProgress, target wire.Stream) bool {
	return got.Stalled || got.End >= target.End && (!target.EOF || got.EOF)
}

// stuck says that an agent's line may be stuck in a full journal.
func (p outputPass) stuck(k child) bool {
	s, got := p.status[k], p.seen[k]
	return (s.Stdout.Full || s.Stderr.Full || got.Stdout.Full || got.Stderr.Full) && got.unsure()
}

// reached says the pass read every agent as far as the box had come when it
// began, or as much as one visit reads: the live loop reads the rest. With a
// full journal, only an idle pass tells whether a line that isn't whole is stuck,
// and admission opens no box before that, or before the pass is late.
func (p outputPass) reached() bool {
	for k, s := range p.status {
		got := p.seen[k]
		if !p.late && p.stuck(k) || !got.More && (!caughtUp(got.Stdout, s.Stdout) || !caughtUp(got.Stderr, s.Stderr)) {
			return false
		}
	}
	return true
}

// Leave admission closed. Drain even while queries are pending. A child
// can need journal space before it reads more input. On every pass reload
// new bindings and closes, including those caused by our own observations.
func (r *router) reconcile(ctx context.Context, b box) (outputPass, error) {
	if r.client.Instance() != b.Instance || b.Instance == "" {
		return outputPass{}, errStale
	}
	if _, err := r.watch(ctx, 0, 0); err != nil {
		return outputPass{}, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	var group sync.WaitGroup
	defer func() { cancel(nil); group.Wait() }()
	var done chan struct{}
	var pass outputPass
	var asked bool
	begun := time.Now()
	for {
		w, err := r.work(ctx, b)
		if err != nil {
			return outputPass{}, cmp.Or(context.Cause(ctx), err)
		}
		if done == nil && !asked {
			w.calls, asked = append(w.calls, w.asks...), true
		}
		if done == nil && len(w.calls) != 0 {
			for _, call := range w.calls {
				group.Go(func() {
					if err := call(ctx); err != nil {
						cancel(err)
					}
				})
			}
			done = make(chan struct{})
			go func() { group.Wait(); close(done) }()
		}
		if done == nil && pass.owner != nil && (!pass.More || pass.reached()) {
			var released bool
			pass.held = w.held // of which the box may still list some
			if n := pass.listed - len(pass.seen); n < 0 || n > w.held || len(w.agents) != len(pass.seen) {
				return outputPass{}, refuse(child{}, "its processes don't match the saved ones", errStale)
			}
			for _, k := range w.agents {
				p, ok := pass.status[k]
				got := pass.seen[k]
				if !ok || p.LastID > w.last[k] || !got.More && (!caughtUp(got.Stdout, p.Stdout) || !caughtUp(got.Stderr, p.Stderr)) {
					return outputPass{}, refuse(k, "its writes or output don't match the saved ones", errStale)
				}
				if p.Exit != nil || p.ExitUnknown {
					if err := r.release(ctx, k, pass, false); err == nil {
						released = true
					} else if err != errReleaseWaiting && !r.setAside(ctx, k, "release", err) {
						return outputPass{}, err
					}
				}
			}
			if !released {
				return pass, ctx.Err()
			}
			pass = outputPass{}
			continue
		}
		if done == nil || len(w.agents) != 0 {
			pass, err = r.readBox(ctx, w.agents, pass, nil, func(child, adapter.Live) {})
			if err != nil {
				return outputPass{}, cmp.Or(context.Cause(ctx), err)
			}
			pass.late = time.Since(begun) > openAnyway
			if pass.blocked {
				return pass, refuse(pass.Stalled[0], "its unread output blocks the box", errReleaseWaiting)
			}
		}
		if done != nil {
			idle := 100 * time.Millisecond
			if pass.More && len(w.agents) != 0 {
				idle = 0
			}
			select {
			case <-done:
				// Reconfirm from durable positions against a fresh watch.
				done, pass, begun = nil, outputPass{}, time.Now()
			case <-ctx.Done():
			case <-time.After(idle):
			}
			if err := context.Cause(ctx); err != nil {
				return outputPass{}, err
			}
		}
	}
}
