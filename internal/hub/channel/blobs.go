package channel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/uploads"
)

func (c *Channel) relayPullFiles(ctx context.Context, coord Coordinator, term string, pull *Pull) error {
	for i := range pull.Msgs {
		m := &pull.Msgs[i]
		for j := range m.Files {
			f := &m.Files[j]
			if err := c.relayFile(ctx, coord, term, m.Msg, j+1, f); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Channel) relayFile(ctx context.Context, target Coordinator, term, msg string, ord int, f *agentwire.File) error {
	in, err := c.OpenBlob(f.Blob)
	if err != nil {
		return err
	}
	defer in.Close()
	buf := make([]byte, 4<<20)
	for off := int64(0); ; {
		size := min(int64(len(buf)), f.Bytes-off)
		n, err := io.ReadFull(in, buf[:size])
		if err != nil {
			return err
		}
		last := off+int64(n) == f.Bytes
		chunk := agentwire.FileChunk{Term: term, Msg: msg, Ord: ord, File: *f, Off: off, Data: buf[:n], Last: last}
		err = target.WriteAgentFrame(ctx, agentwire.Relay{File: &chunk})
		if err != nil {
			return err
		}
		off += int64(n)
		if last {
			f.Path = chunk.File.Path
			if f.Path == "" {
				return errors.New("attachment path missing")
			}
			f.SHA256 = ""
			break
		}
	}
	return nil
}

type uploadsKey struct{}
type socketUpload struct {
	blob  uploads.Upload
	data  []byte
	since int64
}

func (s *Service) socketBlob(ctx context.Context, agent hub.Agent, p ownerProcess, event agentwire.Event) (any, error) {
	c := s.channel
	since, err := switchOn(ctx, c.store.DB, ref(agent), p)
	if err != nil {
		return nil, err
	}
	if since == 0 {
		return nil, refuse("chat_off")
	}
	queue, ok := ctx.Value(uploadsKey{}).(map[string]*socketUpload)
	if !ok {
		return nil, refuse("bad_request")
	}
	switch event.Op {
	case "blob.put":
		var req agentwire.BlobPut
		if json.Unmarshal(event.Params, &req) != nil {
			return nil, refuse("bad_request")
		}
		u, err := c.BeginBlob(ctx, Principal(ref(agent)), req, "")
		if err != nil {
			return nil, err
		}
		queue[u.File.Blob] = &socketUpload{blob: u, since: since}
		return agentwire.BlobReady{Blob: u.File.Blob, Chunk: agentwire.BlobChunk}, nil
	case "blob.data":
		var data agentwire.BlobData
		if json.Unmarshal(event.Params, &data) != nil {
			return nil, refuse("bad_request")
		}
		u := queue[data.Blob]
		if u == nil || data.Off != int64(len(u.data)) {
			return nil, refuse("bad_attachment")
		}
		if since != u.since {
			c.dropSocketUpload(ctx, queue, data.Blob)
			return nil, refuse("chat_off")
		}
		if data.Off == 0 {
			limit := c.limits.Attach.Text
			if _, process := blob.SniffImage(data.Data); process != nil {
				limit = c.limits.Attach.Image
			}
			if u.blob.File.Bytes > limit {
				c.dropSocketUpload(ctx, queue, data.Blob)
				return nil, refuse("too_large")
			}
		}
		if len(data.Data) > agentwire.BlobChunk || data.Off+int64(len(data.Data)) > u.blob.File.Bytes {
			return nil, refuse("bad_attachment")
		}
		u.data = append(u.data, data.Data...)
		if int64(len(u.data)) != u.blob.File.Bytes {
			return struct{}{}, nil
		}
		delete(queue, data.Blob)
		f, err := c.FinishAuthorized(ctx, u.blob, u.data, func(db *sql.Conn) error {
			current, err := switchOn(ctx, db, ref(agent), p)
			if err == nil && current != u.since {
				return refuse("chat_off")
			}
			return err
		})
		if err != nil {
			_, _ = c.store.DB.ExecContext(ctx, `DELETE FROM blobs WHERE id=? AND state='pending'`, u.blob.File.Blob)
			if e, ok := err.(*agentwire.Refusal); ok && e.Code == "bad_type" {
				return nil, refuse("bad_attachment")
			}
		}
		return f, err
	}
	return nil, refuse("bad_request")
}

func (c *Channel) dropSocketUpload(ctx context.Context, queue map[string]*socketUpload, id string) {
	delete(queue, id)
	_, _ = c.store.DB.ExecContext(ctx, `DELETE FROM blobs WHERE id=? AND state='pending'`, id)
}
