// Package uploads stores files while they wait for a message.
package uploads

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/store"
)

type Store struct {
	store  *store.Store
	Limits blob.Limits
	now    func() time.Time
	swept  func([]string)
}

// New also cleans up unfinished or expired uploads left while the hub was down.
func New(ctx context.Context, db *store.Store, limits blob.Limits, swept func([]string)) (*Store, error) {
	c := &Store{store: db, Limits: limits.OrDefault(), now: time.Now, swept: swept}
	return c, c.Sweep(ctx)
}

func (c *Store) Sweep(ctx context.Context) error {
	var ids []string
	err := c.store.Tx(ctx, func(db *sql.Conn) error {
		var err error
		ids, err = c.sweepBlobs(ctx, db, c.now().UnixMilli())
		return err
	})
	if err == nil && len(ids) > 0 {
		c.RemoveBlobs(ids)
		if c.swept != nil {
			c.swept(ids)
		}
	}
	return err
}

var blobID = regexp.MustCompile(`^blb_[a-z2-7]{16}$`)

func ValidBlob(id string) bool { return blobID.MatchString(id) }

type Upload struct {
	File       agentwire.File
	State, Upl string
}

func (c *Store) BeginBlob(ctx context.Context, uploader string, req agentwire.BlobPut, media string) (Upload, error) {
	h, err := hex.DecodeString(req.SHA256)
	if err != nil || len(h) != sha256.Size || req.Name == "" {
		return Upload{}, agentwire.Refuse("bad_type")
	}
	limits := c.Limits
	limit := max(limits.Image, limits.Text)
	switch {
	case strings.HasPrefix(media, "text/"):
		limit = limits.Text
	case media == "image/png" || media == "image/jpeg" || media == "image/gif" || media == "image/webp":
		limit = limits.Image
	case media == "image/svg+xml" || media == "image/heic" || media == "image/heif":
		return Upload{}, agentwire.Refuse("bad_type")
	}
	if req.Bytes < 0 || req.Bytes > limit {
		return Upload{}, agentwire.Refuse("too_large")
	}
	id := hub.ID("blb_", 10)
	name := blob.CleanName(req.Name)
	u := Upload{File: agentwire.File{Blob: id, Name: name, Bytes: req.Bytes, SHA256: hex.EncodeToString(h)}, State: "pending", Upl: uploader}
	now := c.now().UnixMilli()
	err = c.store.Tx(ctx, func(db *sql.Conn) error {
		var stored int64
		if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(bytes),0) FROM blobs WHERE state!='deleted'`).Scan(&stored); err != nil {
			return err
		}
		if stored > limits.Store-req.Bytes {
			return agentwire.Refuse("storage_full")
		}
		if strings.HasPrefix(uploader, "agent:") {
			var pending int
			var size int64
			if err := db.QueryRowContext(ctx, `SELECT count(*),COALESCE(sum(bytes),0) FROM blobs WHERE state='pending' AND uploader=?`, uploader).Scan(&pending, &size); err != nil {
				return err
			}
			if pending >= 2 || size > (20<<20)-req.Bytes {
				return agentwire.Refuse("too_many_files")
			}
		}
		_, err := db.ExecContext(ctx, `INSERT INTO blobs(id,state,uploader,name,media,kind,bytes,sha256,created_at)
			VALUES(?,'pending',?,?,'','text',?,?,?)`, id, uploader, name, req.Bytes, h, now)
		return err
	})
	return u, err
}

func (c *Store) Blob(ctx context.Context, id string) (Upload, error) {
	var u Upload
	u.File.Blob = id
	var sum []byte
	err := c.store.DB.QueryRowContext(ctx, `SELECT state,uploader,name,media,bytes,sha256,COALESCE(width,0),COALESCE(height,0),COALESCE(frames,0)
		FROM blobs WHERE id=?`, id).Scan(&u.State, &u.Upl, &u.File.Name, &u.File.Media, &u.File.Bytes, &sum, &u.File.Width, &u.File.Height, &u.File.Frames)
	u.File.SHA256 = hex.EncodeToString(sum)
	return u, err
}

func (c *Store) FinishBlob(ctx context.Context, u Upload, data []byte) (agentwire.File, error) {
	return c.FinishAuthorized(ctx, u, data, nil)
}

func (c *Store) FinishAuthorized(ctx context.Context, u Upload, data []byte, authorize func(*sql.Conn) error) (agentwire.File, error) {
	f := u.File
	if !ValidBlob(f.Blob) || u.State != "pending" {
		return f, agentwire.Refuse("conflict")
	}
	media, process := blob.SniffImage(data)
	limits := c.Limits
	limit, kind := limits.Text, "text"
	if process != nil {
		limit, kind = limits.Image, "image"
	}
	if int64(len(data)) > limit {
		return f, agentwire.Refuse("too_large")
	}
	sum := sha256.Sum256(data)
	if int64(len(data)) != f.Bytes || f.SHA256 != hex.EncodeToString(sum[:]) {
		return f, agentwire.Refuse("bad_attachment")
	}
	if process != nil {
		out, image, err := process(data)
		if err != nil {
			return f, agentwire.Refuse(err.Error())
		}
		data = out
		f.Width, f.Height, f.Frames = image.Width, image.Height, image.Frames
	} else {
		media, _ = blob.Sniff(f.Name, data)
		if media == "" {
			return f, agentwire.Refuse("bad_type")
		}
	}
	sum = sha256.Sum256(data)
	f.Media, f.SHA256, f.Bytes = media, hex.EncodeToString(sum[:]), int64(len(data))
	dir := c.store.BlobDir()
	if err := store.PrivateDir(dir); err != nil {
		return f, err
	}
	tmp, err := os.CreateTemp(dir, ".put-")
	if err != nil {
		return f, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil || closeErr != nil {
		return f, errors.Join(err, closeErr)
	}
	path := filepath.Join(dir, f.Blob)
	err = c.store.Tx(ctx, func(db *sql.Conn) error {
		if authorize != nil {
			if err := authorize(db); err != nil {
				return err
			}
		}
		var allowed bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM blobs WHERE id=? AND uploader=? AND state='pending' AND created_at>?)`,
			f.Blob, u.Upl, c.now().Add(-time.Hour).UnixMilli()).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return agentwire.Refuse("conflict")
		}
		if strings.HasPrefix(u.Upl, "dev_") {
			if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM devices WHERE id=? AND revoked_at IS NULL)`, u.Upl).Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return agentwire.Refuse("forbidden")
			}
		}
		var stored int64
		if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(bytes),0) FROM blobs WHERE state!='deleted' AND id<>?`, f.Blob).Scan(&stored); err != nil {
			return err
		}
		if stored > limits.Store-f.Bytes {
			return agentwire.Refuse("storage_full")
		}
		if err := os.Rename(tmp.Name(), path); err != nil {
			return err
		}
		_, err := db.ExecContext(ctx, `UPDATE blobs SET state='ready',media=?,kind=?,bytes=?,sha256=?,width=NULLIF(?,0),height=NULLIF(?,0),frames=NULLIF(?,0)
			WHERE id=?`, media, kind, f.Bytes, sum[:], f.Width, f.Height, f.Frames, f.Blob)
		if err != nil {
			_ = os.Remove(path)
		}
		return err
	})
	return f, err
}

func (c *Store) OpenBlob(id string) (*os.File, error) {
	if !ValidBlob(id) {
		return nil, os.ErrNotExist
	}
	return os.Open(filepath.Join(c.store.BlobDir(), id))
}

func (c *Store) RemoveBlobs(ids []string) {
	for _, id := range ids {
		if ValidBlob(id) {
			_ = os.Remove(filepath.Join(c.store.BlobDir(), id))
		}
	}
}

// An upload that nothing has taken is kept this long once it is all there, as it
// may wait in a message that isn't written yet, and one that isn't, an hour.
const uploadKept = 7 * 24 * time.Hour

// sweepBlobs removes the records of the uploads that are too old, and names
// them: their files are still to be removed.
func (c *Store) sweepBlobs(ctx context.Context, db *sql.Conn, now int64) ([]string, error) {
	rows, err := db.QueryContext(ctx, `DELETE FROM blobs WHERE attached=0 AND state!='deleted'
		AND (created_at<=? OR state='pending' AND created_at<=?) RETURNING id`,
		now-uploadKept.Milliseconds(), now-time.Hour.Milliseconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// State is an upload as device may be told of it: a file that was sent is every
// paired device's, one that wasn't only its uploader's. It isn't ok for one that
// the hub doesn't have, or not for this device.
func (c *Store) State(ctx context.Context, device, id string) (u Upload, ok bool, err error) {
	if !ValidBlob(id) {
		return u, false, nil
	}
	var mine bool
	err = c.store.DB.QueryRowContext(ctx, `SELECT uploader=? OR attached=1 AND state='ready' FROM blobs
		WHERE id=? AND state!='deleted'`, device, id).Scan(&mine)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !mine {
		return u, false, nil
	}
	if err == nil {
		u, err = c.Blob(ctx, id)
	}
	return u, err == nil, err
}
