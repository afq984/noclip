// Package fileview reads a file for the app's file view: a bounded preview, or
// one chunk of a download. A coordinator reads its machine's files with it, and
// the hub its host's.
package fileview

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/filelink"
	"github.com/afq984/noclip/internal/hub/blob"
)

var errUnknownSizeLimit = errors.New("file with unknown size exceeds the 1 MiB download limit")

type fileReader interface {
	io.Reader
	io.Seeker
	Stat() (os.FileInfo, error)
}

const (
	maxFileReads = 4
	// turnWait is how long a read waits for an earlier one of its file or for a
	// free slot. It is shorter than the hub waits for an answer, so that the
	// reason gets there.
	turnWait = 3 * time.Second
)

// Pool bounds the reads under way. Its zero value is ready.
type Pool struct {
	mu    sync.Mutex
	paths map[string]bool // of the reads under way
	freed chan struct{}   // closed, and made anew, as a read ends
}

// Read runs open for a path, one read of a path at a time and maxFileReads in
// all. Another, as of a second or a fifth download, waits its turn. A canceled
// request keeps its path and slot until the underlying syscall returns.
func (p *Pool) Read(ctx context.Context, path string, open func(context.Context) (coordapi.FileContents, error)) coordapi.FileContents {
	turn, cancel := context.WithTimeout(ctx, turnWait)
	defer cancel()
	p.mu.Lock()
	if p.paths == nil {
		p.paths, p.freed = make(map[string]bool, maxFileReads), make(chan struct{})
	}
	for p.paths[path] || len(p.paths) >= maxFileReads {
		same, freed := p.paths[path], p.freed
		p.mu.Unlock()
		select {
		case <-freed:
		case <-turn.Done():
			if same {
				return coordapi.FileContents{
					Error: "read_pending", Reason: "Still waiting for an earlier read of this file. Try again later.",
				}
			}
			return coordapi.FileContents{Error: "busy"}
		}
		p.mu.Lock()
	}
	p.paths[path] = true
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.paths, path)
		close(p.freed)
		p.freed = make(chan struct{})
	}()

	out, err := open(ctx)
	if errors.Is(err, os.ErrNotExist) {
		out.Error = "gone"
	} else if errors.Is(err, errUnknownSizeLimit) {
		out.Error, out.Reason = "too_large", err.Error()
	} else if err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		out.Error, out.Reason = "unreadable", err.Error()
	}
	return out
}

type fileContextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r fileContextReader) Read(buf []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.r.Read(buf)
	if stop := r.ctx.Err(); stop != nil {
		return n, stop
	}
	return n, err
}

// Open reads what a request asks of its file. A picture up to the size image, if
// that is above the preview limit, is still shown as one.
func Open(ctx context.Context, request coordapi.FileRead, image int64) (coordapi.FileContents, error) {
	if err := ctx.Err(); err != nil {
		return coordapi.FileContents{}, err
	}
	file, info, err := filelink.OpenRegular(request.Path)
	if err != nil {
		return coordapi.FileContents{}, err
	}
	defer file.Close()
	large := info.Size() > coordapi.FilePreviewLimit && info.Size() <= image
	if request.Offset != nil {
		out, err := fileDownload(ctx, file, info, *request.Offset)
		if err == nil && large && *request.Offset == 0 {
			out.Media, _ = blob.SniffImage(out.Data)
		}
		return out, err
	}
	if large {
		head := make([]byte, 512)
		n, err := io.ReadFull(fileContextReader{ctx, file}, head)
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
			return coordapi.FileContents{}, err
		}
		if media, _ := blob.SniffImage(head[:n]); media != "" {
			revision := fileRevision(info)
			return coordapi.FileContents{Size: info.Size(), Modified: info.ModTime().UnixMilli(), Kind: "image", Media: media, Revision: &revision}, nil
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return coordapi.FileContents{}, err
		}
	}
	return filePreview(ctx, file, info, request.Path)
}

func fileDownload(ctx context.Context, file fileReader, info os.FileInfo, offset int64) (coordapi.FileContents, error) {
	out := coordapi.FileContents{Size: info.Size(), Modified: info.ModTime().UnixMilli()}
	if offset < 0 || offset > out.Size {
		return out, errors.New("download offset is outside the file")
	}
	reader := fileContextReader{ctx, file}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if out.Size == 0 {
		data, err := io.ReadAll(io.LimitReader(reader, coordapi.FileUnknownSizeDownloadLimit+1))
		if err != nil {
			return out, err
		}
		if len(data) > coordapi.FileUnknownSizeDownloadLimit {
			return out, errUnknownSizeLimit
		}
		out.Whole, out.Data, out.Size = true, data, int64(len(data))
	} else {
		data := make([]byte, min(int64(coordapi.FileChunkSize), out.Size-offset))
		if offset != 0 {
			if _, err := file.Seek(offset, io.SeekStart); err != nil {
				return out, err
			}
		}
		n, err := io.ReadFull(reader, data)
		out.EOF = errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
		if err != nil && !out.EOF {
			return out, err
		}
		out.Data = data[:n]
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	before := fileRevision(info)
	after, err := file.Stat()
	if err != nil {
		return out, err
	}
	if before != fileRevision(after) || info.Size() != after.Size() {
		return out, errors.New("file changed during download")
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	out.Revision = &before
	if offset == 0 && out.Size <= coordapi.FilePreviewLimit {
		out.Media, _ = blob.SniffImage(out.Data)
	}
	return out, nil
}

func fileRevision(info os.FileInfo) coordapi.FileRevision {
	stat := info.Sys().(*syscall.Stat_t)
	return coordapi.FileRevision{
		Device: uint64(stat.Dev), Inode: uint64(stat.Ino),
		ModifiedNS: info.ModTime().UnixNano(), ChangedNS: stat.Ctim.Nano(),
	}
}

func filePreview(ctx context.Context, file fileReader, info os.FileInfo, path string) (coordapi.FileContents, error) {
	out := coordapi.FileContents{Size: info.Size(), Modified: info.ModTime().UnixMilli(), Kind: "large"}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if out.Size > coordapi.FilePreviewLimit {
		return out, nil
	}
	data, err := io.ReadAll(io.LimitReader(fileContextReader{ctx, file}, coordapi.FilePreviewLimit+1))
	if err != nil {
		return out, err
	}
	current, err := file.Stat()
	if err != nil {
		return out, err
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	out.Size = current.Size()
	if info.Size() == 0 && out.Size == 0 && len(data) > coordapi.FileUnknownSizeDownloadLimit {
		out.Kind = "unknown_large"
		return out, nil
	}
	// A complete short read is common for virtual files with a nominal size.
	if out.Size == 0 && info.Size() == 0 ||
		len(data) <= coordapi.FilePreviewLimit && int64(len(data)) < out.Size {
		out.Size = int64(len(data))
	}
	out.Modified = current.ModTime().UnixMilli()
	if out.Size > coordapi.FilePreviewLimit || len(data) > coordapi.FilePreviewLimit {
		return out, nil
	}
	if media, _ := blob.SniffImage(data); media != "" {
		out.Kind, out.Media = "image", media
		// A picture's address is for one version of it.
		revision := fileRevision(current)
		out.Revision = &revision
	} else if !Text(data, path) {
		out.Kind = "binary"
	} else {
		out.Kind, out.Data = "text", data
	}
	return out, nil
}

// Text classifies bounded preview bytes after checking for pictures.
func Text(data []byte, path string) bool {
	return utf8.Valid(data) && bytes.IndexByte(data, 0) < 0 && !svg(data, path)
}

func svg(data []byte, path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".svg", ".svgz":
		return true
	}
	data = bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	if len(data) == 0 || data[0] != '<' {
		return false
	}
	reader := xml.NewDecoder(bytes.NewReader(data))
	for {
		token, err := reader.Token()
		if err != nil {
			return false
		}
		if root, ok := token.(xml.StartElement); ok {
			return root.Name.Local == "svg"
		}
	}
}
