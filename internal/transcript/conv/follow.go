package conv

import (
	"context"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"os"
)

// Follower is caller-owned incremental scan state. It retains only a file
// fingerprint and byte cursor, never transcript rows. Callers reset their reducer
// on replacement, truncation, or a changed generation/anchor. Not concurrent-safe.
type Follower struct {
	info   os.FileInfo
	gen    string
	off    int64
	anchor uint32
}

func (f *Follower) Scan(ctx context.Context, s Service, reset func(), visit func(transcript.Event)) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	path, e := s.path()
	if e != nil {
		return e
	}
	info, e := os.Stat(path)
	if e != nil {
		return e
	}
	if jsonl.SameSnapshot(f.info, info) {
		return nil
	}
	r, e := s.open()
	if e != nil {
		return e
	}
	defer r.Close()
	a, e := r.Anchor(f.off)
	appendOnly := e == nil && f.info != nil && os.SameFile(f.info, r.Info) &&
		r.Size > f.info.Size() && r.Gen == f.gen && a == f.anchor && r.End >= f.off
	if !appendOnly {
		f.off = 0
		reset()
	}
	// A failed/cancelled scan must reset the reducer on retry, not double-count
	// any events already visited during this attempt.
	f.info = nil
	for f.off < r.End {
		if e := ctx.Err(); e != nil {
			return e
		}
		row, ok, e := r.Next(f.off)
		if e != nil {
			return e
		}
		if !ok {
			break
		}
		for _, ev := range s.row(row) {
			visit(ev)
		}
		f.off = row.Next
	}
	f.anchor, e = r.Anchor(f.off)
	if e != nil {
		return e
	}
	f.gen, f.info = r.Gen, r.Info
	return nil
}
