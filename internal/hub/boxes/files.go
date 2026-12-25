package boxes

// The files the user attaches to a message to a host agent. The message is the
// user's words and, under them, noclip's note with a path for each file: a copy
// that the agent reads itself. send_files says which files a line carried, so
// that the conversation shows them in the note's place.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/transcript"
)

// Attachments is where a host agent's attached files are, and how many a
// message takes.
type Attachments struct {
	Blobs, Copies string // the hub's blobs, and the folder of the agents' copies
	Limits        blob.Limits
}

// TakeFiles lets messages to host agents carry files. Set it once, before any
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

// copy writes the agent's copy of each of the device's uploads. It is never the
// blob itself: an agent may change what it is given. A copy of one that the
// message then doesn't take goes with the upload (RemoveAttached).
func (a Attachments) copy(ctx context.Context, db *sql.DB, device string, ids []string) error {
	for _, id := range ids[:min(len(ids), a.Limits.PerMessage)] {
		f, ok, err := attachedFile(ctx, db, device, id)
		if err != nil {
			return err
		}
		if !ok {
			continue // the save says so
		}
		if err := copyFile(filepath.Join(a.Blobs, id), a.path(f)); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(from, to string) (err error) {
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
	_, err = io.Copy(out, in)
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

// take is a message's files, marked as sent, in the transaction that saves the
// message. A reason refuses it for good.
func (a Attachments) take(ctx context.Context, c *sql.Conn, device string, ids []string) (files []transcript.File, reason string, err error) {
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

// notedPath is a line of the note.
var notedPath = regexp.MustCompile(`^> /.*/(blb_[a-z2-7]{16})/[^/]+$`)

// sentWithFirst is the files of each message with these words whose first file this
// is. It looks through the files that were sent, which are fewer than the messages.
const sentWithFirst = `SELECT f.ord,f.blob,f.name,f.media,f.bytes,f.width,f.height FROM send_files first
	CROSS JOIN box_requests r USING(box,source,request_key) CROSS JOIN send_files f USING(box,source,request_key)
	WHERE first.ord=0 AND first.blob=? AND r.kind='message' AND r.body_sha=? ORDER BY r.box,r.hub_id,f.ord`

// NotedFiles reads a message with noclip's note where nothing but its text is
// known, as in a session's file: the user's own words, and the files. The text
// comes back as it is unless the hub sent these words with just these files:
// anybody can write the note, or copy it.
func NotedFiles(ctx context.Context, db *store.Store, text string) (words string, files []transcript.File, err error) {
	words = withoutNote(text)
	_, paths, _ := strings.Cut(text[len(words):], attachedNote+"\n")
	var ids []string
	for path := range strings.SplitSeq(paths, "\n") {
		m := notedPath.FindStringSubmatch(path)
		if m == nil {
			return text, nil, nil
		}
		ids = append(ids, m[1])
	}
	rows, err := db.DB.QueryContext(ctx, sentWithFirst, ids[0], promptDigest([]promptBlock{{Kind: "text", Data: []byte(words)}}))
	if err != nil {
		return text, nil, err
	}
	defer rows.Close()
	same := func(f transcript.File, id string) bool { return f.Blob == id }
	for rows.Next() {
		var ord int
		var f transcript.File
		if err := rows.Scan(&ord, &f.Blob, &f.Name, &f.Media, &f.Bytes, &f.Width, &f.Height); err != nil {
			return text, nil, err
		}
		if ord == 0 { // the next message
			if slices.EqualFunc(files, ids, same) {
				break
			}
			files = nil
		}
		files = append(files, f)
	}
	if err := rows.Err(); err != nil || !slices.EqualFunc(files, ids, same) {
		return text, nil, err
	}
	return words, files, nil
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
