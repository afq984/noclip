package boxes

import (
	"bytes"
	"context"
	"errors"
	"math"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// Observe may end the batch at an earlier offending frame. It saves
// both prefixes, state and faults together. Reload before publishing
// live frames or releasing either prefix.
type commitOutput func(context.Context, child, adapter.Input, adapter.Output, ...streamRange) error

type streamProgress struct {
	first   int64 // oldest byte still in the box, as far as it has said
	End     int64 // read cursor, including any uncommitted suffix
	EOF     bool  // confirmed at the committed position
	Full    bool
	Stalled bool
}

type readProgress struct {
	Stdout, Stderr     streamProgress
	savedOut, savedErr int64 // committed offsets, excluding any read-ahead
	More, Partial      bool
	Capped             bool // no further reads on either pipe
	automatic          bool // closing because of the fault
	Failed             bool // the visit ended in an error of the agent's own
}

// Serialize visits through the last confirmation. A waiter must load
// fresh positions even if it arrived while the previous visit was idle.
func (r *router) readTurn(ctx context.Context, process int) (func(), error) {
	for {
		r.mu.Lock()
		wait := r.readers[process]
		if wait == nil {
			wait = make(chan struct{})
			r.readers[process] = wait
			r.mu.Unlock()
			return func() {
				r.mu.Lock()
				delete(r.readers, process)
				close(wait)
				r.mu.Unlock()
			}, nil
		}
		r.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (l localRecords) outputStart(ctx context.Context, k child) (adapter.Input, error) {
	var in adapter.Input
	c := &in.Checkpoint
	err := l.db.DB.QueryRowContext(ctx, `SELECT s.harness,coalesce(s.session,''),p.stdout_consumed,p.stderr_consumed,
		coalesce(p.adapter_version,0),p.adapter_state FROM box_starts s
		JOIN box_processes p USING(box,instance,process) JOIN box_instances i USING(box,instance)
		JOIN box_drivers d USING(box,job,agent,harness) JOIN boxes b ON b.id=s.box
		WHERE s.box=? AND s.instance=? AND s.process=? AND s.job=? AND s.start_id=? AND b.runtime_dir=?
		AND b.phase='running' AND i.revision=b.launch_revision AND s.revision=i.revision AND i.retired_at IS NULL
		AND s.kind='agent' AND s.harness `+inRuns+` AND p.forget_state='kept'
		AND (d.disposition='live' OR EXISTS (SELECT 1 FROM box_stream_ranges f
			WHERE f.box=s.box AND f.instance=s.instance AND f.process=s.process
			AND f.kind='fault' AND f.code='driver_inactive'))`,
		k.Box, k.Instance, k.Process, k.Job, k.ID, l.runtime).Scan(&in.Harness, &in.Session, &c.Stdout, &c.Stderr, &c.Version, &c.State)
	return in, err
}

// Each round gives both pipes a read. Even a confirmation can return
// new data. EOF with read-ahead ends a frame but still needs a final read.
func (s *streamProgress) read(ctx context.Context, b *client.Box, process int, stream string, saved int64, faults *[]streamRange) (client.Output, error) {
	if s.EOF || s.Stalled {
		return client.Output{EOF: s.EOF}, nil
	}
	o, err := b.Read(ctx, process, stream, s.End, saved)
	gap, missing := errors.AsType[*client.GapError](err)
	reply, refused := errors.AsType[*client.ReplyError](err)
	if missing || refused && reply.Message == "invalid offset" {
		f := streamRange{Stream: stream, Start: saved, Code: "gap"}
		if missing && gap.First > saved {
			f.End = &gap.First
			s.first = gap.First
		}
		*faults = append(*faults, f)
		s.Stalled = true
		return client.Output{}, nil
	}
	if refused {
		return client.Output{}, errors.New("box refused output read")
	}
	if err != nil {
		return client.Output{}, err
	}
	n := int64(len(o.Data))
	if o.First != saved || n > 64<<10 || s.End > math.MaxInt64-n || o.EOF && n != 0 {
		return client.Output{}, client.ErrProtocol
	}
	s.EOF = o.EOF && s.End == saved
	s.End += n
	s.Full = o.Full
	return o, nil
}

// A reader lives for one visit. Keep read-ahead only until we reach the
// available end. A later visit starts from both durable positions.
type outputReader struct {
	readProgress
	k           child
	goodThrough int64 // absolute end of publishable stdout
	scratch     []byte
	in          adapter.Input
	commit      commitOutput
	publish     func(adapter.Live)
}

// readOutput drains both pipes, including after exit and during recovery.
func (r *router) readOutput(ctx context.Context, k child, unchanged int64, commit commitOutput, publish func(adapter.Live)) (readProgress, error) {
	ctx, done, err := r.begin(ctx, false)
	if err != nil {
		return readProgress{}, err
	}
	defer done()
	if k.Box != r.local.id || k.Instance != r.client.Instance() {
		return readProgress{}, errStale
	}
	release, err := r.readTurn(ctx, k.Process)
	if err != nil {
		return readProgress{}, err
	}
	defer release()
	if err := r.reserveLine(ctx); err != nil {
		return readProgress{}, err
	}
	defer func() { <-r.pool }()
	in, err := r.local.outputStart(ctx, k)
	if err != nil {
		return readProgress{}, err
	}
	if commit == nil {
		commit = r.local.commitOutput
	}
	x := outputReader{k: k, in: in, commit: commit, publish: publish}
	if err := x.drain(ctx, r, unchanged); err != nil {
		if !r.again(ctx, k, "read", err) {
			r.pause()
		}
		return readProgress{}, err
	}
	x.savedOut, x.savedErr = x.in.Checkpoint.Stdout, x.in.Checkpoint.Stderr
	return x.readProgress, nil
}

// Only the new bytes can finish the split line. Leave it out
// of stderr-only decodes until LF, the line bound or true EOF.
func (x *outputReader) feed(out client.Output) []byte {
	line := x.in.Stdout
	if len(line) == 0 {
		line = out.Data
	} else {
		if cap(line)-len(line) < len(out.Data) {
			if x.scratch == nil {
				x.scratch = make([]byte, 0, lineSpace)
			}
			line = append(x.scratch[:0], line...)
		}
		line = append(line, out.Data...)
	}
	x.in.Stdout = nil
	if out.EOF || len(line) >= adapter.MaxLine || bytes.IndexByte(out.Data, '\n') >= 0 {
		x.in.Stdout, line = line, nil
	}
	return line
}

func (x *outputReader) checkCap(ctx context.Context, l localRecords) error {
	k := x.k
	err := l.db.DB.QueryRowContext(ctx, `SELECT count(*)>0,coalesce(max(reason GLOB 'auto:*'),0),
 coalesce(min(start_offset) FILTER(WHERE stream='stdout'),?)
 FROM box_stream_ranges WHERE box=? AND instance=? AND process=? AND kind='fault'`,
		int64(math.MaxInt64), k.Box, k.Instance, k.Process).Scan(&x.Capped, &x.automatic, &x.goodThrough)
	if x.Capped {
		x.Stdout.Stalled, x.Stderr.Stalled = true, true
	}
	return err
}

var errPendingSteer = errors.New("waiting for the prompt write to settle")

func (x *outputReader) drain(ctx context.Context, r *router, unchanged int64) error {
	c := &x.in.Checkpoint
	x.Stdout.End, x.Stderr.End = max(c.Stdout, unchanged), c.Stderr
	if err := x.checkCap(ctx, r.local); err != nil {
		return err
	}
	if x.Capped {
		return nil
	}
	box := &boxTime{callTimeout} // through the whole visit
	for round := 1; ; round++ {
		var faults []streamRange
		read := func(s *streamProgress, name string, saved int64) (client.Output, error) {
			call, done := box.call(ctx)
			defer done()
			return s.read(call, r.client, x.k.Process, name, saved, &faults)
		}
		var out client.Output
		if unchanged <= c.Stdout {
			var err error
			out, err = read(&x.Stdout, "stdout", c.Stdout)
			if err != nil {
				return err
			}
		}
		diag, err := read(&x.Stderr, "stderr", c.Stderr)
		if err != nil {
			return err
		}
		line := x.feed(out)
		x.in.Stderr = diag.Data
		x.in.StdoutEOF, x.in.StderrEOF = out.EOF, diag.EOF
		before := c.Stdout
		if err := x.consume(ctx, r.local, faults); err != nil {
			if errors.Is(err, errPendingSteer) {
				// Retry from the saved checkpoint after the writer or recovery gets a pass.
				x.More, x.Partial = true, false
				return nil
			}
			return err
		}
		if x.Capped {
			return nil
		}
		if len(line) != 0 && !x.Stdout.Stalled {
			x.in.Stdout = line
		}
		x.Partial = x.Stdout.End > c.Stdout && !x.Stdout.Stalled && before == c.Stdout
		// A cut line can advance stdout even on an empty EOF reply.
		if len(out.Data)+len(diag.Data) == 0 && before == c.Stdout {
			return nil
		}
		// Extend a busy visit only to let one split line finish.
		if round >= 8 && (!x.Partial || len(out.Data) == 0 || round >= adapter.MaxLine/(64<<10)+1) {
			x.More = true
			return nil
		}
	}
}

// Decode any remaining frames with the state at the actual commit
// boundary. A split line needs another read before it can advance.
func (x *outputReader) consume(ctx context.Context, l localRecords, faults []streamRange) error {
	in := &x.in
	for {
		d, err := codecs[in.Harness].decode(*in)
		if err != nil {
			return err
		}
		if len(d.Faults) != 0 {
			// An unusable state or oversized line stops stdout.
			// Raw stderr is still safe to count.
			x.Stdout.Stalled = true
			d.Stderr = int64(len(in.Stderr))
		}
		if d.Stdout == 0 && d.Stderr == 0 {
			if len(d.Faults)+len(faults) == 0 {
				return nil
			}
			// A fault alone cannot install a new decoder state.
			d.Version, d.State = in.Version, in.State
		}
		if err := x.commit(ctx, x.k, *in, d, faults...); err != nil {
			return err
		}
		p, err := position(ctx, l.db.DB, x.k)
		if err != nil {
			return err
		}
		n := p.Stdout - in.Checkpoint.Stdout
		if n < 0 || n > d.Stdout || p.Stderr-in.Checkpoint.Stderr != d.Stderr {
			return errStale
		}
		if err := x.checkCap(ctx, l); err != nil {
			return err
		}
		if !x.Capped && n < d.Stdout && (n == 0 || in.Stdout[n-1] != '\n') {
			return errStale
		}
		for _, item := range d.Live {
			if item.End <= p.Stdout && item.End <= x.goodThrough {
				item.Frame = bytes.Clone(item.Frame)
				x.publish(item)
			}
		}
		in.Checkpoint = adapter.Checkpoint{Stdout: p.Stdout, Stderr: p.Stderr, Version: p.Version, State: p.State}
		if d.Moved != "" || in.Session == "" { // unless another agent has that session
			if err := l.db.DB.QueryRowContext(ctx, "SELECT coalesce(session,'') FROM box_starts WHERE box=? AND job=?", x.k.Box, x.k.Job).Scan(&in.Session); err != nil {
				return err
			}
		}
		in.Stdout, in.Stderr, faults = in.Stdout[n:], nil, nil
		if x.Capped || x.Stdout.Stalled && n == d.Stdout {
			in.Stdout = nil
		}
		if n == 0 || len(in.Stdout) == 0 {
			return nil
		}
	}
}
