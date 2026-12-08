package agentcli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
)

func uploadFiles(ctx context.Context, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	c, err := connectAs(ctx, agentwire.Hello{Client: "cli", Version: 2}, time.Second, nil)
	if err != nil {
		return nil, err
	}
	defer c.close()
	return uploadOn(c, paths)
}

func uploadOn(c *client, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	if len(paths) > 10 {
		return nil, agentwire.Refuse("too_many_files")
	}
	uploads := make([]string, 0, len(paths))
	for _, path := range paths {
		id, err := uploadFile(c, path)
		if err != nil {
			return nil, err
		}
		uploads = append(uploads, id)
	}
	return uploads, nil
}

func uploadFile(c *client, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", agentwire.Refuse("bad_attachment")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", agentwire.Refuse("bad_attachment")
	}
	const maxUpload = 10 << 20
	if info.Size() > maxUpload {
		return "", agentwire.Refuse("too_large")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxUpload+1))
	if err != nil {
		return "", agentwire.Refuse("bad_attachment")
	}
	if len(data) > maxUpload {
		return "", agentwire.Refuse("too_large")
	}
	sha := sha256.Sum256(data)
	var ready agentwire.BlobReady
	if err := c.call("blob.put", agentwire.BlobPut{Name: filepath.Base(path), Bytes: int64(len(data)), SHA256: hex.EncodeToString(sha[:])}, &ready); err != nil {
		return "", err
	}
	if ready.Chunk <= 0 || ready.Chunk > agentwire.BlobChunk || ready.Blob == "" {
		return "", agentwire.Refuse("internal")
	}
	for off := 0; ; {
		n := min(ready.Chunk, len(data)-off)
		if err := c.call("blob.data", agentwire.BlobData{Blob: ready.Blob, Off: int64(off), Data: data[off : off+n]}, nil); err != nil {
			return "", err
		}
		off += n
		if off == len(data) {
			break
		}
	}
	return ready.Blob, nil
}

func firstAnswer(msgs []agentwire.Msg) *agentwire.ChatAnswer {
	if len(msgs) == 1 {
		return msgs[0].Answer
	}
	return nil
}
