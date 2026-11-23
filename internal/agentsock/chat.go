package agentsock

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"net/http"
	"strings"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/redact"
)

type upload struct {
	req   agentwire.BlobPut
	raw   hash.Hash
	off   int64
	image bool
	data  []byte
}

func (s *Server) chatUpload(conn *peerConn, event *agentwire.Event) (bool, *agentwire.Refusal) {
	conn.mu.Lock()
	defer conn.mu.Unlock()
	switch event.Op {
	case "blob.put":
		var req agentwire.BlobPut
		if json.Unmarshal(event.Params, &req) != nil || req.Bytes < 0 {
			return false, agentwire.Refuse("bad_request")
		}
		conn.beginUpload = &req
		return true, nil
	case "blob.data":
		var part agentwire.BlobData
		if json.Unmarshal(event.Params, &part) != nil || len(part.Data) > agentwire.BlobChunk {
			return false, agentwire.Refuse("bad_request")
		}
		u := conn.uploads[part.Blob]
		if u == nil || part.Off != u.off || u.off+int64(len(part.Data)) > u.req.Bytes {
			return false, agentwire.Refuse("bad_attachment")
		}
		if u.off == 0 {
			// The hub checks the content again using the strict parser.
			u.image = strings.HasPrefix(http.DetectContentType(part.Data), "image/")
			if !u.image && u.req.Bytes > 1<<20 {
				delete(conn.uploads, part.Blob)
				return false, agentwire.Refuse("too_large")
			}
		}
		_, _ = u.raw.Write(part.Data)
		u.off += int64(len(part.Data))
		if !u.image {
			u.data = append(u.data, part.Data...)
		}
		if u.off != u.req.Bytes {
			return u.image, nil
		}
		delete(conn.uploads, part.Blob)
		sha, err := hex.DecodeString(u.req.SHA256)
		if err != nil || !bytes.Equal(u.raw.Sum(nil), sha) {
			return false, agentwire.Refuse("bad_attachment")
		}
		if !u.image {
			part.Data = []byte(redact.Text(string(u.data)))
			part.Off = 0
			event.RedactedBlob = true
			event.Params, _ = json.Marshal(part)
		}
		return true, nil
	}
	return true, nil
}

func (c *peerConn) rememberUpload(frame agentwire.Frame) {
	if c.beginUpload == nil {
		return
	}
	defer func() { c.beginUpload = nil }()
	var ready agentwire.BlobReady
	if frame.Err == nil && json.Unmarshal(frame.OK, &ready) == nil && ready.Blob != "" {
		if c.uploads == nil {
			c.uploads = make(map[string]*upload)
		}
		c.uploads[ready.Blob] = &upload{req: *c.beginUpload, raw: sha256.New()}
	}
}
