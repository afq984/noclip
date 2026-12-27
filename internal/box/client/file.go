package client

import (
	"context"
	"net"

	"github.com/afq984/noclip/internal/box/wire"
)

// Files is a private connection for one transfer or one page's lookups.
// Use it sequentially. Close can interrupt a read. Never redial on failure.
type Files struct {
	b *Box
	c net.Conn
}

func (b *Box) Files(ctx context.Context) (*Files, error) {
	c, err := b.dial(ctx)
	if err != nil {
		return nil, err
	}
	return &Files{b, c}, nil
}

func (f *Files) Close() { f.b.disown(f.c) }

func (f *Files) Read(ctx context.Context, path string, offset int64, count int) (*wire.FileChunk, error) {
	q := wire.Request{Op: "file", Path: path, Offset: offset, Count: count}
	if !q.ValidFile() {
		return nil, ErrProtocol
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var reply wire.FileReply
	err := exchange(ctx, f.c, func() error {
		if err := wire.Write(f.c, q); err != nil {
			return err
		}
		return wire.Read(f.c, &reply)
	})
	if err != nil {
		f.Close()
		return nil, err
	}
	if reply.Chunk == nil {
		switch reply.Error {
		case "unknown process", "gone", "denied", "folder", "special", "busy", "changed", "unreadable":
			return nil, &ReplyError{"file", reply.Error}
		}
	} else if reply.Error == "" && validChunk(q, reply.Chunk) {
		return reply.Chunk, nil
	}
	f.Close()
	return nil, ErrProtocol
}

func validChunk(q wire.Request, c *wire.FileChunk) bool {
	n := len(c.Data)
	if c.Offset != q.Offset || c.Size < 0 || n > q.Count || c.Size > 0 && q.Offset > c.Size {
		return false
	}
	if q.Count == 0 {
		return !c.EOF
	}
	if c.Size == 0 {
		// A short read must be the last. A full read needs one more
		// request to distinguish EOF from an unknown amount still to come.
		return c.EOF == (n < q.Count)
	}
	left := c.Size - q.Offset
	return int64(n) == min(left, int64(q.Count)) && c.EOF == (int64(n) == left)
}
