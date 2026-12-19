package agentsock

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
)

func TestAttachmentNamePassesThroughToRelay(t *testing.T) {
	token := "sk-proj-" + strings.Repeat("p", 32)
	name := "report-" + token + ".log"
	put, _ := json.Marshal(agentwire.BlobPut{Name: name, Bytes: 12, SHA256: strings.Repeat("ab", 32)})
	event := agentwire.Event{Op: "blob.put", Params: put}
	var conn peerConn
	s := new(Server)
	if relay, err := s.chatUpload(&conn, &event); !relay || err != nil {
		t.Fatalf("begin: %v, %v", relay, err)
	}
	var forwarded agentwire.BlobPut
	if err := json.Unmarshal(event.Params, &forwarded); err != nil {
		t.Fatal(err)
	}
	if forwarded.Name != name || conn.beginUpload == nil || *conn.beginUpload != forwarded ||
		forwarded.Bytes != 12 || forwarded.SHA256 != strings.Repeat("ab", 32) {
		t.Fatalf("forwarded metadata: %+v", forwarded)
	}
}

// Text chunks are forwarded as they arrive, with the same bytes. The size and
// digest of the whole upload are still checked on the last chunk.
func TestTextUploadChunksPassThrough(t *testing.T) {
	token := "sk-proj-" + strings.Repeat("p", 48)
	body := []byte("BM fixture API_KEY=" + token)
	begin := func(size int64, digest []byte) (*peerConn, *Server, *upload) {
		conn, s := new(peerConn), new(Server)
		put, _ := json.Marshal(agentwire.BlobPut{Name: "fixture.log", Bytes: size, SHA256: fmt.Sprintf("%x", sha256.Sum256(digest))})
		if relay, err := s.chatUpload(conn, &agentwire.Event{Op: "blob.put", Params: put}); !relay || err != nil {
			t.Fatalf("begin: %v, %v", relay, err)
		}
		ready, _ := json.Marshal(agentwire.BlobReady{Blob: "fixture"})
		conn.rememberUpload(agentwire.Frame{OK: ready})
		return conn, s, conn.uploads["fixture"]
	}
	chunk := func(conn *peerConn, s *Server, off int64, data []byte) (agentwire.Event, bool, *agentwire.Refusal) {
		params, _ := json.Marshal(agentwire.BlobData{Blob: "fixture", Off: off, Data: data})
		event := agentwire.Event{Op: "blob.data", Params: params}
		relay, err := s.chatUpload(conn, &event)
		return event, relay, err
	}

	conn, s, _ := begin(int64(len(body)), body)
	for _, part := range []struct {
		off  int64
		data []byte
	}{{0, body[:10]}, {10, body[10:]}} {
		event, relay, err := chunk(conn, s, part.off, part.data)
		var forwarded agentwire.BlobData
		if decode := json.Unmarshal(event.Params, &forwarded); !relay || err != nil || decode != nil || forwarded.Off != part.off || !bytes.Equal(forwarded.Data, part.data) {
			t.Fatalf("chunk at %d: forwarded=%v err=%v", part.off, relay, err)
		}
	}
	if conn.uploads["fixture"] != nil {
		t.Fatal("finished upload was kept")
	}

	conn, s, _ = begin(int64(len(body)), []byte("other"))
	if _, relay, err := chunk(conn, s, 0, body); relay || err == nil || err.Code != "bad_attachment" {
		t.Fatalf("wrong digest: forwarded=%v err=%v", relay, err)
	}
	conn, s, _ = begin(int64(len(body)), body)
	if _, relay, err := chunk(conn, s, 5, body[:10]); relay || err == nil || err.Code != "bad_attachment" {
		t.Fatalf("wrong offset: forwarded=%v err=%v", relay, err)
	}
	conn, s, upload := begin(10<<20, body)
	if _, relay, err := chunk(conn, s, 0, body); relay || err == nil || err.Code != "too_large" || upload.off != 0 {
		t.Fatalf("oversized text: forwarded=%v err=%v offset=%d", relay, err, upload.off)
	}
}
