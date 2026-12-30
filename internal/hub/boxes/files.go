package boxes

// The files the user attaches to a message to an agent. The message is the
// user's words and, under them, noclip's note with a path for each file: a copy
// that the agent reads itself. send_files says which files a line carried, so
// that the conversation shows them in the note's place.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/transcript"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Attachments is where an agent's attached files are, and how many a
// message takes.
type Attachments struct {
	Blobs, Copies string // the hub's blobs, and the folder of the agents' copies
	Limits        blob.Limits
}

// TakeFiles lets messages to agents carry files. Set it once, before any
// box call.
func (m *Manager) TakeFiles(a Attachments) { m.files = &a }

// attachedNote begins noclip's note under the words of a message with files.
const attachedNote = transcript.AttachedNote + ", saved on this computer. Read them first:"

var blobName = regexp.MustCompile(`^blb_[a-z2-7]{16}$`)

// attached reads a message's payload.blocks: the uploads, by their IDs.
func attached(blocks []promptBlock) (ids []string, ok bool) {
	var list []struct{ Blob string }
	if len(blocks) != 1 || json.Unmarshal(blocks[0].Data, &list) != nil || len(list) == 0 {
		return nil, false
	}
	for _, b := range list {
		if !blobName.MatchString(b.Blob) {
			return nil, false
		}
		ids = append(ids, b.Blob)
	}
	return ids, true
}

// attachedFile is one upload that a message may take: finished, and the
// device's that sends it.
func attachedFile(ctx context.Context, row interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, device, id string) (f transcript.File, ok bool, err error) {
	f.Blob = id
	err = row.QueryRowContext(ctx, `SELECT name,media,bytes,coalesce(width,0),coalesce(height,0) FROM blobs
		WHERE id=? AND uploader=? AND state='ready'`, id, device).Scan(&f.Name, &f.Media, &f.Bytes, &f.Width, &f.Height)
	if errors.Is(err, sql.ErrNoRows) {
		return f, false, nil
	}
	f.Name = fileName(f.Name)
	return f, err == nil, err
}

// fileName is an upload's name as it stands in a path on a line of the note.
func fileName(name string) string { return blob.CleanName(printable(name)) }

// printable takes out what could end a line of what noclip writes, or can't be
// seen in it: control and format characters and the line separators.
func printable(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return -1
		}
		return r
	}, text)
}

func (a Attachments) path(f transcript.File) string {
	return filepath.Join(a.Copies, f.Blob, f.Name)
}

// give runs only after checking the whole list. Copies is used to compose
// the note. Only the Host branch may use it as a filesystem path.
func (a Attachments) give(ctx context.Context, r *router, files []transcript.File) (*Attachments, string, error) {
	if r == nil {
		return nil, "", ErrNotOpen
	}
	// Leave time in the send's deadline to save a definitive refusal.
	// A retry after an unanswered send starts over at the first file.
	budget := 25 * time.Second
	if d, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(d)/5*4)
	}
	call, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	reason, err := a.copyAll(call, r, files)
	if errors.Is(call.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return nil, "copy_timeout", nil
	}
	if reason != "" || err != nil {
		return nil, reason, err
	}
	return &a, "", nil
}

func (a *Attachments) copyAll(ctx context.Context, r *router, files []transcript.File) (string, error) {
	if r.local.id == launch.HostID {
		for _, f := range files {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if err := copyFile(filepath.Join(a.Blobs, f.Blob), a.path(f), f.Bytes); err != nil {
				return "", err
			}
		}
		return "", ctx.Err()
	}
	if !r.client.CanAttach() {
		return "old_box", nil
	}
	release, code := r.uploads.take(ctx, fileSlot{box: r.local.id})
	if code != "" {
		return "", ErrNotOpen
	}
	defer release()
	ctx, done, err := r.begin(ctx, true)
	if err != nil {
		return "", ErrNotOpen
	}
	defer done()
	a.Copies = filepath.Join(r.home, attachedDir)
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		data, err := readUpload(filepath.Join(a.Blobs, f.Blob), f.Bytes)
		if errors.Is(err, os.ErrNotExist) {
			return "file_gone", nil
		}
		if err != nil || int64(len(data)) != f.Bytes {
			return "copy_failed", nil
		}
		cmd := client.Command{
			Dir: r.home, Env: []string{"PATH=/usr/bin:/bin", "LC_ALL=C"},
			Args: []string{"/bin/sh", "-c", publishFile, "copy", attachedDir, f.Blob, f.Name, strconv.Itoa(len(data))},
		}
		out, err := r.client.Attach(ctx, cmd, data, 4096)
		if err == nil && string(out) == "ok\n" {
			continue
		}
		return copyFailure(ctx, r, out, err)
	}
	return "", nil
}

func copyFailure(ctx context.Context, r *router, out []byte, err error) (string, error) {
	log.Printf("box %s: attachment copy failed (%v), output %q", r.local.id, err, out)
	reply, refused := errors.AsType[*client.ReplyError](err)
	switch {
	case refused && reply.Message == wire.AttachBusy:
		return "", ErrNotOpen
	case errors.Is(err, context.DeadlineExceeded):
		return "", err
	case errors.Is(err, client.ErrNoAttach):
		return "old_box", nil
	case ctx.Err() != nil || r.ctx.Err() != nil:
		return "", ErrNotOpen
	case err != nil:
		return "copy_failed", nil
	case strings.Contains(string(out), "No space left on device"), strings.Contains(string(out), "Disk quota exceeded"):
		return "no_room", nil
	default:
		return "copy_failed", nil
	}
}

func readUpload(path string, size int64) ([]byte, error) {
	in, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	return io.ReadAll(io.LimitReader(in, size+1))
}

const attachedDir = ".noclip-attached"

// Run in the box's home. Names are arguments, never shell text. Always
// replace an earlier copy: an agent can edit it without changing its size.
// Send diagnostics back only to recognize a full disk, never to the app.
const publishFile = `
set -e
exec 2>&1
umask 077
enter() {
    if test -L "$1"; then echo "attachment directory is a link"; exit 1; fi
    mkdir -p "$1"
    cd -P "$1"
}
enter "$1"
# Sweep only while no writer holds the directory. Take a shared
# lock before creating a temporary file and keep it through rename.
exec 3<.
if flock -xn 3; then
    find -P . -mindepth 2 -maxdepth 2 -path './blb_*/.part-*' -type f -delete 2>/dev/null || :
fi
flock -s 3
enter "$2"
trap 'exit 1' TERM
trap 'if test -n "$tmp"; then rm -f "$tmp"; fi' EXIT
tmp=$(mktemp .part-XXXXXXXX)
head -c "$4" >"$tmp"
test "$(wc -c <"$tmp")" = "$4" || { echo "short attachment"; exit 1; }
sync "$tmp"
mv -fT "$tmp" "./$3"
tmp=
sync . .. ../..
echo ok
`

// copyFile copies an upload of size bytes; a file that has another size by now
// makes no copy.
func copyFile(from, to string, size int64) (err error) {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(to), 0700); err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(to), ".part-") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	n, err := io.Copy(out, io.LimitReader(in, size+1)) // no more, however it has grown
	if err == nil && n != size {
		err = fmt.Errorf("attached file: %d bytes stored, %d recorded", n, size)
	}
	if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
		return err
	}
	return os.Rename(out.Name(), to)
}

// RemoveAttached removes the agents' copies of uploads that were never sent.
func RemoveAttached(copies string, ids []string) {
	for _, id := range ids {
		if blobName.MatchString(id) {
			os.RemoveAll(filepath.Join(copies, id))
		}
	}
}

// uploads validates every file before giving the box any.
func (a Attachments) uploads(ctx context.Context, c *sql.Conn, device string, ids []string) (files []transcript.File, reason string, err error) {
	if len(ids) > a.Limits.PerMessage {
		return nil, "too_large", nil
	}
	var size int64
	for _, id := range ids {
		f, ok, err := attachedFile(ctx, c, device, id)
		if err != nil || !ok {
			return nil, "file_gone", err
		}
		files, size = append(files, f), size+f.Bytes
	}
	if size > a.Limits.Message {
		return nil, "too_large", nil
	}
	return files, "", nil
}

// take is a message's files, marked as sent, in the transaction that saves the
// message. A reason refuses it for good.
func (a Attachments) take(ctx context.Context, c *sql.Conn, device string, ids []string) (files []transcript.File, reason string, err error) {
	files, reason, err = a.uploads(ctx, c, device, ids)
	if reason != "" || err != nil {
		return nil, reason, err
	}
	for _, id := range ids {
		if err := changeOne(ctx, c, "UPDATE blobs SET attached=1 WHERE id=?", id); err != nil {
			return nil, "", err
		}
	}
	return files, "", nil
}

// note is what a message with files says to the agent.
func (a Attachments) note(words string, files []transcript.File) string {
	var b strings.Builder
	if words != "" {
		b.WriteString(words + "\n\n")
	}
	b.WriteString(attachedNote)
	for _, f := range files {
		b.WriteString("\n> " + a.path(f))
	}
	return b.String()
}

// withoutNote is the user's own words of a message that has noclip's note.
func withoutNote(text string) string {
	// Where a line begins with it: a file's name, further into one, can say it too.
	if i := strings.LastIndex("\n"+text, "\n"+attachedNote); i >= 0 {
		return strings.TrimSuffix(text[:i], "\n\n")
	}
	return text
}

// saveFiles records the files of the line that request key of device's is.
func saveFiles(ctx context.Context, c *sql.Conn, box, device, key string, files []transcript.File) error {
	for i, f := range files {
		if _, err := c.ExecContext(ctx, `INSERT INTO send_files(box,source,request_key,ord,blob,name,media,bytes,width,height)
			VALUES(?,?,?,?,?,?,?,?,?,?)`, box, device, key, i, f.Blob, f.Name, f.Media, f.Bytes, f.Width, f.Height); err != nil {
			return err
		}
	}
	return nil
}

// sentFiles adds to the records of these lines the files each was sent with.
func (m *Manager) sentFiles(ctx context.Context, box, lines string, records map[string]promptRecord) error {
	rows, err := m.store.DB.QueryContext(ctx, `SELECT r.line_id,f.ord,f.blob,f.name,f.media,f.bytes,f.width,f.height
		FROM box_starts s CROSS JOIN box_requests r INDEXED BY box_request_line ON r.box=s.box AND r.job=s.job
		JOIN send_files f ON f.box=r.box AND f.source=r.source AND f.request_key=r.request_key
		WHERE s.box=?1 AND r.line_id IS NOT NULL AND r.line_id IN (SELECT value FROM json_each(?2))
		ORDER BY r.line_id,f.ord`, box, lines)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		var ord int
		var f transcript.File
		if err := rows.Scan(&line, &ord, &f.Blob, &f.Name, &f.Media, &f.Bytes, &f.Width, &f.Height); err != nil {
			return err
		}
		if r := records[line]; ord == len(r.files) {
			r.files = append(r.files, f)
			records[line] = r
		}
	}
	return rows.Err()
}

// PruneUploads finishes interrupted unlinks. A ready upload without a
// send_files row might belong to someone else.
func PruneUploads(ctx context.Context, db *store.Store) error {
	return (records{db}).pruneUploads(ctx, "")
}

// Check for other owners and bar new use in one transaction. Keep the
// tombstones until the files are gone, including across a kill.
func (r records) pruneUploads(ctx context.Context, box string) error {
	var ids []string
	err := r.db.Tx(ctx, func(c *sql.Conn) error {
		rows, err := c.QueryContext(ctx, `SELECT id FROM blobs
 WHERE attached=1 AND deleted_at IS NULL AND (
   (state='deleted' AND ?1='') OR
   (?1<>'' AND id IN (SELECT blob FROM send_files WHERE box=?1)
    AND id NOT IN (SELECT blob FROM send_files WHERE box<>?1)))`, box)
		if err != nil {
			return err
		}
		defer rows.Close()
		var candidates []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			if !blobName.MatchString(id) {
				return errStale
			}
			candidates = append(candidates, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range candidates {
			// A foreign key can keep a file even when the last box lets it go.
			// Probe the delete before unlinking anything.
			if _, err := c.ExecContext(ctx, "SAVEPOINT probe"); err != nil {
				return err
			}
			_, blocked := c.ExecContext(ctx, "DELETE FROM blobs WHERE id=?", id)
			if _, err := c.ExecContext(ctx, "ROLLBACK TO probe; RELEASE probe"); err != nil {
				return errors.Join(blocked, err)
			}
			if blocked != nil {
				if e, ok := errors.AsType[*sqlite.Error](blocked); ok && e.Code() == sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY {
					continue
				}
				return blocked
			}
			if _, err := c.ExecContext(ctx, "UPDATE blobs SET state='deleted' WHERE id=?", id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	if err != nil || len(ids) == 0 {
		return err
	}
	for _, id := range ids {
		if err := os.Remove(filepath.Join(r.db.BlobDir(), id)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = r.db.DB.ExecContext(ctx, "DELETE FROM blobs WHERE state='deleted' AND id IN (SELECT value FROM json_each(?))", string(list))
	return err
}
