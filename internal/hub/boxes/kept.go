package boxes

// Output that the hub can't use, such as what follows a fault, is saved in
// files in the hub's state before the box lets go of it.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/afq984/noclip/internal/box/client"
)

// keptLimit is the most of one stream that is saved: what a box's journal holds.
var keptLimit int64 = 256 << 20

// keptPath is the file for one stream's output. It begins at the first byte the
// hub didn't use.
func (l localRecords) keptPath(k child, stream string) string {
	return filepath.Join(l.db.LostDir(), fmt.Sprintf("%s-%s-%d-%s", k.Box, k.Instance, k.Process, stream))
}

// keepUnread saves what a release is about to give up, as far as the pass saw
// the box had it. errReleaseWaiting means that it couldn't, and that the agent
// is not to be released.
func (r *router) keepUnread(ctx context.Context, k child, pass outputPass) error {
	got, ok := pass.seen[k]
	if !ok {
		return nil // the release finds that out
	}
	var out, diag int64
	var state string
	err := r.local.db.DB.QueryRowContext(ctx, `SELECT p.stdout_consumed,p.stderr_consumed,p.forget_state`+agentBinding,
		k.Box, k.Instance, k.Process, k.Job, k.ID, r.local.runtime).Scan(&out, &diag, &state)
	if errors.Is(err, sql.ErrNoRows) || err == nil && state != "kept" {
		return nil
	}
	if err != nil {
		return err
	}
	watch := pass.status[k]
	for _, s := range []struct {
		name       string
		saved, end int64
		whole      bool
	}{
		{"stdout", out, watch.Stdout.End, got.Stdout.EOF},
		{"stderr", diag, watch.Stderr.End, got.Stderr.EOF},
	} {
		if s.whole {
			continue // every byte of it was used, or a fault kept it from being
		}
		if _, err := r.keep(ctx, k, s.name, s.saved, s.end, false); err != nil {
			if _, logged := r.unkept.LoadOrStore(k, true); !logged {
				log.Printf("box %s: process %d: not released, as its unread %s can't be saved: %v", k.Box, k.Process, s.name, err)
			}
			return errReleaseWaiting
		}
	}
	return nil
}

// setUnreadAside makes room in a full journal, which all the box's agents share:
// what is in it of a stream that is followed no further is saved, and the box
// drops it. It says whether that made any room.
func (r *router) setUnreadAside(ctx context.Context, known []child, pass outputPass) (made bool) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	for _, k := range known {
		got, p := pass.seen[k], pass.status[k]
		if got.Failed || !got.Stdout.Stalled && !got.Stderr.Stalled {
			continue
		}
		var out, diag int64
		err := r.local.db.DB.QueryRowContext(ctx, `SELECT p.stdout_consumed,p.stderr_consumed`+agentBinding+`
			AND p.forget_state='kept'`, k.Box, k.Instance, k.Process, k.Job, k.ID, r.local.runtime).Scan(&out, &diag)
		for _, s := range []struct {
			name       string
			stalled    bool
			saved, end int64
		}{
			{"stdout", got.Stdout.Stalled, out, p.Stdout.End},
			{"stderr", got.Stderr.Stalled, diag, p.Stderr.End},
		} {
			if err != nil || !s.stalled {
				continue
			}
			var added int64
			added, err = r.keep(ctx, k, s.name, s.saved, s.end, true)
			made = made || added > 0
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			if _, logged := r.unkept.LoadOrStore(k, true); !logged {
				log.Printf("box %s: process %d: its unread output stays in the journal: %v", k.Box, k.Process, err)
			}
		}
	}
	return made
}

// keep adds to a stream's file what the box has from there up to end; saved is
// how much of the stream the hub has used, where the file begins. With confirm
// it lets the box drop each piece once it's on disk. It returns how many bytes
// it added.
func (r *router) keep(ctx context.Context, k child, stream string, saved, end int64, confirm bool) (added int64, err error) {
	path := r.local.keptPath(k, stream)
	var have int64
	if info, err := os.Stat(path); err == nil {
		have = info.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	at := saved + have
	if at >= end {
		return 0, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	for at < end {
		consumed := saved
		if confirm {
			consumed = at
		}
		o, err := r.client.Read(ctx, k.Process, stream, at, consumed)
		if gap, ok := errors.AsType[*client.GapError](err); ok && gap.First > at {
			at = gap.First // those are gone, and can't be saved by anyone
			continue
		}
		if err != nil {
			return added, err
		}
		if len(o.Data) == 0 {
			return added, errors.New("the box's output ends early")
		}
		if at+int64(len(o.Data))-saved > keptLimit {
			return added, errors.New("more than is kept of one stream")
		}
		if _, err := f.Write(o.Data); err != nil {
			return added, err
		}
		if err := f.Sync(); err != nil {
			return added, err
		}
		at += int64(len(o.Data))
		added += int64(len(o.Data))
	}
	if confirm {
		if _, err := r.client.Read(ctx, k.Process, stream, at, at); err != nil {
			return added, err
		}
	}
	return added, syncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
