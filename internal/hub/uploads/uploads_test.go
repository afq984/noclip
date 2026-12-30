package uploads

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/store"
)

func database(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// A finished upload waits a week for its message, an unfinished one an hour. A
// sent one stays. Only its uploader is told of one that wasn't sent.
func TestUploadsKept(t *testing.T) {
	c, err := New(t.Context(), database(t), blob.DefaultLimits(), nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c.now = func() time.Time { return now }
	ctx := t.Context()
	upload := func(name string, finish bool) string {
		data := []byte(name)
		u, err := c.BeginBlob(ctx, "owner_a", agentwire.BlobPut{Name: name, Bytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}, "text/plain")
		if err == nil && finish {
			_, err = c.FinishBlob(ctx, u, data)
		}
		if err != nil {
			t.Fatal(err)
		}
		return u.File.Blob
	}
	waiting, unfinished, sent := upload("waiting", true), upload("unfinished", false), upload("sent", true)
	if _, err := c.store.DB.ExecContext(ctx, "UPDATE blobs SET attached=1 WHERE id=?", sent); err != nil {
		t.Fatal(err)
	}
	has := func(device, id, state string) {
		t.Helper()
		u, ok, err := c.State(ctx, device, id)
		if err != nil || ok != (state != "") || u.State != state {
			t.Error(device, id, u.State, ok, err, "want", state)
		}
	}
	has("owner_a", waiting, "ready")
	has("owner_a", unfinished, "pending")
	has("owner_b", waiting, "")
	has("owner_b", unfinished, "")
	has("owner_b", sent, "ready")
	has("owner_a", "blb_nothing", "")
	var swept []string
	c.swept = func(ids []string) { swept = append(swept, ids...) }
	sweep := func(after time.Duration) {
		t.Helper()
		now = now.Add(after)
		if err := c.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	sweep(2 * time.Hour)
	has("owner_a", waiting, "ready")
	has("owner_a", unfinished, "")
	sweep(uploadKept - 3*time.Hour)
	has("owner_a", waiting, "ready")
	sweep(2 * time.Hour)
	has("owner_a", waiting, "")
	has("owner_a", sent, "ready")
	if !slices.Equal(swept, []string{unfinished, waiting}) {
		t.Error("told of", swept)
	}
	if f, err := c.OpenBlob(waiting); err == nil {
		f.Close()
		t.Error("the swept upload's file is left")
	}
}

// What the hub swept while it was down is told of too.
func TestSweptAtStart(t *testing.T) {
	ctx := t.Context()
	db := database(t)
	_, err := db.DB.ExecContext(ctx, `INSERT INTO blobs(id,state,uploader,name,media,kind,bytes,sha256,created_at)
		VALUES('blb_aaaaaaaaaaaaaaaa','ready','owner_a','a','text/plain','text',1,x'',0)`)
	if err != nil {
		t.Fatal(err)
	}
	var swept []string
	if _, err := New(ctx, db, blob.DefaultLimits(), func(ids []string) { swept = ids }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(swept, []string{"blb_aaaaaaaaaaaaaaaa"}) {
		t.Error("told of", swept)
	}
}
