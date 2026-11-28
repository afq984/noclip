package agentsock

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
)

func TestAttachmentNameRedactedBeforeRelay(t *testing.T) {
	secret := "sk-proj-" + strings.Repeat("p", 32)
	name := "report-" + secret + ".log"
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
	if forwarded.Name != "report-sk-p"+strings.Repeat("•", len(secret)-4)+".log" ||
		conn.beginUpload == nil || *conn.beginUpload != forwarded ||
		forwarded.Bytes != 12 || forwarded.SHA256 != strings.Repeat("ab", 32) {
		t.Fatalf("forwarded metadata: %+v", forwarded)
	}
}

func TestBMPPrefixStillTakesBoundedTextPath(t *testing.T) {
	secret := "sk-proj-" + strings.Repeat("p", 48)
	body := []byte("BM fixture API_KEY=" + secret)
	for _, size := range []int64{int64(len(body)), 10 << 20} {
		var conn peerConn
		s := new(Server)
		put, _ := json.Marshal(agentwire.BlobPut{Name: "fixture.log", Bytes: size, SHA256: fmt.Sprintf("%x", sha256.Sum256(body))})
		if relay, err := s.chatUpload(&conn, &agentwire.Event{Op: "blob.put", Params: put}); !relay || err != nil {
			t.Fatalf("begin: %v, %v", relay, err)
		}
		ready, _ := json.Marshal(agentwire.BlobReady{Blob: "fixture"})
		conn.rememberUpload(agentwire.Frame{OK: ready})
		upload := conn.uploads["fixture"]
		data, _ := json.Marshal(agentwire.BlobData{Blob: "fixture", Data: body})
		event := agentwire.Event{Op: "blob.data", Params: data}
		relay, err := s.chatUpload(&conn, &event)
		if size > 1<<20 {
			if relay || err == nil || err.Code != "too_large" || len(upload.data) != 0 || upload.off != 0 {
				t.Fatalf("oversized upload: forwarded=%v err=%v buffered=%d offset=%d", relay, err, len(upload.data), upload.off)
			}
			continue
		}
		var redacted agentwire.BlobData
		if decode := json.Unmarshal(event.Params, &redacted); !relay || err != nil || decode != nil || !event.RedactedBlob ||
			!strings.HasPrefix(string(redacted.Data), "BM fixture") || strings.Contains(string(redacted.Data), secret) {
			t.Fatalf("text was not redacted: forwarded=%v err=%v transformed=%v", relay, err, event.RedactedBlob)
		}
	}
}
