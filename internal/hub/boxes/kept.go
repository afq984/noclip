package boxes

// Output that the hub can't use, such as what follows a fault, is saved in
// files in the hub's state before the box lets go of it. A stream's files are
// pieces named by the place in the stream where each begins. Of a long one the
// first piece and the last ones are kept: what went wrong, and how it ended.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/box/client"
)

var (
	keptPiece int64 = 16 << 20 // the size of one file
	keptTotal int64 = 4 << 30  // of all of them; the hub deletes none but a long stream's middle
	syncKept        = (*os.File).Sync
)

const keptLast = 2 // the pieces kept beside a stream's first

var errKeptFull = errors.New("the saved output of agents takes all it may")

// keptPrefix begins the paths of one stream's files.
func (l localRecords) keptPrefix(k child, stream string) string {
	// Keep even a name from an old record in a single path component.
	name := fmt.Sprintf("%s-%s-%d-%s-", k.Box, k.Instance, k.Process, stream)
	return filepath.Join(l.db.LostDir(), url.PathEscape(name))
}

type piece struct{ at, size int64 }

func piecePath(prefix string, at int64) string { return fmt.Sprintf("%s%020d", prefix, at) }

// kept is the pieces of a stream, in its order, and the size of all files.
func kept(prefix string) (mine []piece, total int64, err error) {
	entries, err := os.ReadDir(filepath.Dir(prefix))
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	for _, e := range entries { // by name, and so by place
		info, err := e.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		total += info.Size()
		if rest, ok := strings.CutPrefix(e.Name(), filepath.Base(prefix)); ok {
			if at, err := strconv.ParseInt(rest, 10, 64); err == nil {
				mine = append(mine, piece{at, info.Size()})
			}
		}
	}
	return mine, total, nil
}

// keptNote is what a loss record says of a stream given up from saved to end.
func (l localRecords) keptNote(k child, stream string, saved, end int64) string {
	prefix := l.keptPrefix(k, stream)
	pieces, _, _ := kept(prefix) // unreadable reads as nothing kept
	var note, gone []string
	if len(pieces) != 0 {
		note = append(note, "kept in "+prefix+"*")
	}
	at := saved
	for _, p := range append(pieces, piece{at: end}) {
		if p.at > at {
			gone = append(gone, fmt.Sprintf("%d-%d", at, p.at))
		}
		at = max(at, p.at+p.size)
	}
	if len(gone) != 0 {
		note = append(note, "not kept: bytes "+strings.Join(gone, ", "))
	}
	return strings.Join(note, "; ")
}

// journalFull says that a box's agents had no room left for output.
func journalFull(pass outputPass) bool {
	for _, p := range pass.status {
		if p.Stdout.Full || p.Stderr.Full {
			return true
		}
	}
	return false
}

// keepUnread saves what a release is about to give up, as far as the pass saw
// the box had it. errReleaseWaiting means that it couldn't, and that the agent
// is not to be released yet: only while the journal has room, as the others
// must not wait for this one's saving, and nothing of it was dropped before.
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
		_, err := r.keep(ctx, k, s.name, s.saved, s.end, false)
		_, dropped := r.dropped.Load(agentFailure{k, s.name}) // some of it is lost already
		if err == nil || errors.Is(err, errKeptFull) || (dropped || journalFull(pass)) && ctx.Err() == nil {
			continue // the loss record says what isn't kept
		}
		if _, logged := r.unkept.LoadOrStore(k, true); !logged {
			log.Printf("box %s: process %d: not released, as its unread %s can't be saved: %v", k.Box, k.Process, s.name, err)
		}
		return errReleaseWaiting
	}
	r.unkept.Delete(k)
	return nil
}

// setUnreadAside makes room in a full journal, which all the box's agents share:
// what is in it of a stream that is followed no further is saved, and the box
// drops it, saved or not. It says whether that made any room.
func (r *router) setUnreadAside(ctx context.Context, known []child, pass outputPass) (made bool) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	for _, k := range known {
		got, p := pass.seen[k], pass.status[k]
		if got.Failed || !got.Stdout.Stalled && !got.Stderr.Stalled {
			continue
		}
		var out, diag int64
		if r.local.db.DB.QueryRowContext(ctx, `SELECT p.stdout_consumed,p.stderr_consumed`+agentBinding+`
			AND p.forget_state='kept'`, k.Box, k.Instance, k.Process, k.Job, k.ID, r.local.runtime).Scan(&out, &diag) != nil {
			continue
		}
		for _, s := range []struct {
			name       string
			stalled    bool
			saved, end int64
		}{
			{"stdout", got.Stdout.Stalled, out, p.Stdout.End},
			{"stderr", got.Stderr.Stalled, diag, p.Stderr.End},
		} {
			if !s.stalled || s.end <= s.saved {
				continue
			}
			added, err := r.keep(ctx, k, s.name, s.saved, s.end, true)
			if ctx.Err() != nil {
				return made // the next pass goes on from what is saved
			}
			if err != nil {
				if _, logged := r.unkept.LoadOrStore(k, true); !logged {
					log.Printf("box %s: process %d: dropping %s that can't be saved: %v", k.Box, k.Process, s.name, err)
				}
				// Reading at the end lets the box drop all before it.
				stream := agentFailure{k, s.name}
				if to, ok := r.dropped.Load(stream); !ok || to.(int64) < s.end {
					if _, err := r.client.Read(ctx, k.Process, s.name, s.end, s.end); err == nil {
						r.dropped.Store(stream, s.end)
						made = true
					}
				}
			}
			made = made || added > 0
		}
	}
	return made
}

// keep saves what the box has of a stream from where its files end up to end;
// saved is how much the hub has used, where they begin. With confirm it lets the
// box drop each part once it's on disk. It returns how many bytes it added.
func (r *router) keep(ctx context.Context, k child, stream string, saved, end int64, confirm bool) (added int64, err error) {
	if saved >= end {
		return 0, nil
	}
	prefix := r.local.keptPrefix(k, stream)
	pieces, total, err := kept(prefix)
	if err != nil {
		return added, err
	}
	at := saved
	if n := len(pieces); n != 0 {
		// A previous save may have stopped before syncing the file or folder.
		last := pieces[n-1]
		if err := syncPath(piecePath(prefix, last.at)); err != nil {
			return 0, err
		}
		at = max(at, last.at+last.size)
	}
	dir := filepath.Dir(prefix)
	if at >= end {
		return 0, syncPath(dir)
	}
	if confirm && len(pieces) != 0 { // an earlier save may have left the name unsynced
		if err := syncPath(dir); err != nil {
			return 0, err
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return added, err
	}
	var f *os.File
	var synced int64
	syncFile := func() error {
		// A second sync can succeed after losing the writes. Make the
		// next pass read them from the box again.
		if err := syncKept(f); err != nil {
			return errors.Join(err, f.Truncate(synced))
		}
		return nil
	}
	// With confirm a part must be on disk before the box drops it. Else a file is
	// synced once, before it's closed, and nothing is given up until all are.
	done := func() error {
		var err error
		if !confirm {
			err = syncFile()
		}
		err = errors.Join(err, f.Close())
		f = nil
		return err
	}
	defer func() {
		if f != nil {
			err = errors.Join(err, done())
		}
		if err == nil && !confirm {
			err = syncPath(dir)
		}
	}()
	for at < end {
		// Of what is left only the end is kept, once the first piece is full.
		if len(pieces) != 0 && pieces[0].size >= keptPiece {
			at = max(at, end-keptLast*keptPiece)
		}
		consumed := saved
		if confirm {
			consumed = at
		}
		o, err := r.client.Read(ctx, k.Process, stream, at, consumed)
		if gap, ok := errors.AsType[*client.GapError](err); ok && gap.First > at {
			at = gap.First // dropped before
			continue
		}
		if err != nil {
			return added, err
		}
		size := int64(len(o.Data))
		if size == 0 {
			return added, errors.New("the box's output ends early")
		}
		if total+size > keptTotal {
			return added, errKeptFull
		}
		n := len(pieces)
		fits := n != 0 && pieces[n-1].at+pieces[n-1].size == at && pieces[n-1].size < keptPiece
		if !fits {
			pieces = append(pieces, piece{at: at})
		}
		if !fits || f == nil {
			if f != nil {
				if err := done(); err != nil {
					return added, err
				}
			}
			if f, err = os.OpenFile(piecePath(prefix, pieces[len(pieces)-1].at), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600); err != nil {
				return added, err
			}
			synced = pieces[len(pieces)-1].size
		}
		if _, err := f.Write(o.Data); err != nil {
			return added, err
		}
		if confirm {
			if err := syncFile(); err != nil {
				return added, err
			}
			synced += size
		}
		pieces[len(pieces)-1].size += size
		total, at, added = total+size, at+size, added+size
		for len(pieces) > 1+keptLast { // the middle goes, the oldest first
			if err := os.Remove(piecePath(prefix, pieces[1].at)); err != nil {
				return added, err
			}
			total -= pieces[1].size
			pieces = slices.Delete(pieces, 1, 2)
		}
		if confirm && !fits { // the next read gives up the start of a new file
			if err := syncPath(dir); err != nil {
				return added, err
			}
		}
	}
	if confirm {
		if _, err := r.client.Read(ctx, k.Process, stream, at, at); err != nil {
			return added, err
		}
	}
	return added, nil
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(syncKept(f), f.Close())
}
