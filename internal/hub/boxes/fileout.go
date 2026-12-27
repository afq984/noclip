package boxes

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/fileview"
	"github.com/afq984/noclip/internal/hub/blob"
)

const (
	pictureLimit  = 10 << 20
	pictureHeader = 256 << 10
	pixelLimit    = 50_000_000
)

// FileRequest names a preview, inline picture or download. Version, when
// present, has already been authenticated for this box, path and use.
type FileRequest struct {
	Path     string
	Download bool
	Picture  bool
	Version  string
}

// FileResult starts with a preview or the first bytes of a transfer.
// On success the caller must Close. Use ReadPicture for display or call
// Next until Size bytes in all for a download.
type FileResult struct {
	File    coordapi.FileContents
	Version string
	Next    func() ([]byte, string)
	Close   func()
}

// ReadPicture finishes a bounded picture before the browser starts receiving it.
// Next checks every chunk against the revision of the signed header.
func (r FileResult) ReadPicture(ctx context.Context) ([]byte, string) {
	size := r.File.Size
	data := r.File.Data
	if r.File.Media == "" || size <= 0 || size > pictureLimit || int64(len(data)) > size {
		return nil, "box_reply"
	}
	if int64(len(data)) < size {
		data = append(make([]byte, 0, size), data...)
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, fileFailure(err)
		}
		if int64(len(data)) == size {
			return data, ""
		}
		next, code := r.Next()
		if code != "" {
			return nil, code
		}
		if len(next) == 0 || int64(len(next)) > size-int64(len(data)) {
			return nil, "box_reply"
		}
		data = append(data, next...)
	}
}

func failedFile(code string) FileResult {
	return FileResult{File: coordapi.FileContents{Error: code}}
}

func (m *Manager) ReadFile(ctx context.Context, id string, q FileRequest) FileResult {
	if !(wire.Request{Path: q.Path}).ValidFile() {
		return failedFile("gone")
	}
	first, cancel := context.WithTimeout(ctx, fileWait)
	defer cancel()
	s, code := m.filesFrom(ctx, id, q)
	if code != "" {
		return failedFile(code)
	}
	result := s.fetch(first, ctx, q)
	if result.File.Error != "" {
		s.close()
	} else {
		result.Close = s.close
	}
	return result
}

func pictureDimensions(head []byte) (int, int) {
	w, h, ok := blob.Size(head)
	if !ok || w <= 0 || h <= 0 || w > pixelLimit/h {
		return 0, 0
	}
	if media, _ := blob.SniffImage(head); media == "image/gif" && !blob.GIFFirstFrameFits(head, w, h) {
		return 0, 0
	}
	return w, h
}

func sameFile(a, b *wire.FileChunk) bool {
	return a.Device == b.Device && a.Inode == b.Inode
}

func sameRevision(a, b *wire.FileChunk) bool {
	return sameFile(a, b) && a.Size == b.Size && a.ModifiedNS == b.ModifiedNS && a.ChangedNS == b.ChangedNS
}

// A preview never chases a moving end. Retry growth once, then keep
// the original prefix of the same file. A download needs one revision.
func (s *fileSession) fetch(first, ctx context.Context, q FileRequest) FileResult {
	body := q.Download || q.Picture
	var original *wire.FileChunk
	for {
		start, code := s.read(first, q.Path, 0, wire.MaxFileChunk)
		if code != "" {
			return failedFile(code)
		}
		limit := start.Size
		if original != nil {
			if !sameFile(original, start) || start.Size < original.Size {
				return failedFile("changed")
			}
			limit = original.Size
		}
		// A fetched text may have grown since file.open. Read exactly the
		// signed prefix and verify its contents below. After the first
		// chunk it has the same overall read deadline as a picture.
		prefixCtx := first
		if !body && q.Version != "" {
			prefixCtx = ctx
			part, _, _ := strings.Cut(strings.TrimPrefix(q.Version, "t."), ".")
			n, err := strconv.ParseInt(part, 10, 64)
			if err != nil || n <= 0 || n > coordapi.FilePreviewLimit || limit > 0 && n > limit {
				return failedFile("changed")
			}
			if limit > 0 {
				limit = n
			}
		}
		media, _ := blob.SniffImage(start.Data)
		picture := media != ""
		unknown := start.Size == 0
		end := limit
		switch {
		case unknown:
			end = coordapi.FileUnknownSizeDownloadLimit + 1
		case media != "" && limit <= pictureLimit:
			end = min(end, pictureHeader)
		case body || limit > coordapi.FilePreviewLimit:
			end = min(end, wire.MaxFileChunk)
		}
		data, grew, code := s.prefix(prefixCtx, q.Path, start, end, original != nil)
		if code != "" {
			return failedFile(code)
		}
		if grew {
			if body || media != "" {
				return failedFile("changed")
			}
			if original == nil {
				original = start
				continue
			}
		}
		if unknown {
			limit = int64(len(data))
			if limit > coordapi.FileUnknownSizeDownloadLimit {
				if body {
					return failedFile("too_large")
				}
				return FileResult{File: coordapi.FileContents{Kind: "unknown_large"}}
			}
		}
		if media != "" {
			if w, _ := pictureDimensions(data[:min(len(data), pictureHeader)]); limit > pictureLimit || w == 0 {
				media = ""
			}
		}
		file := coordapi.FileContents{Size: limit, Modified: time.Unix(0, start.ModifiedNS).UnixMilli(), Media: media}
		var version string
		// A box supplies its instance. Only a digest goes into a URL.
		// For a growing log the signed identity and prefix must still
		// match even if its timestamps have advanced.
		digest := func() string {
			return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %d %d %x",
				s.instance, start.Device, start.Inode, sha256.Sum256(data))))
		}
		revision := func() string {
			return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%d %d %d", start.ModifiedNS, start.ChangedNS, limit)))
		}
		switch {
		case media != "":
			file.Kind = "image"
			version = "i." + digest() + "." + revision()
		case limit > coordapi.FilePreviewLimit:
			file.Kind = "large"
		case !picture && !body && fileview.Text(data, q.Path):
			file.Kind, file.Data = "text", data
			prefix := fmt.Sprintf("t.%d.%s.", limit, digest())
			version = prefix + revision()
			if (start.Size > limit || grew) && strings.HasPrefix(q.Version, prefix) {
				version = q.Version
			}
		default:
			file.Kind = "binary"
		}
		if q.Version != "" && q.Version != version {
			return failedFile("changed")
		}
		result := FileResult{File: file, Version: version}
		if body {
			result.File.Data = data
			offset := int64(len(data))
			result.Next = func() ([]byte, string) {
				if offset >= limit {
					return nil, "changed"
				}
				c, code := s.read(ctx, q.Path, offset, int(min(wire.MaxFileChunk, limit-offset)))
				if code != "" {
					return nil, code
				}
				if c.Grew || !sameRevision(start, c) {
					return nil, "changed"
				}
				offset += int64(len(c.Data))
				return c.Data, ""
			}
		}
		return result
	}
}

// Only the requested prefix is buffered. In particular, end never comes
// directly from the size a box reports.
func (s *fileSession) prefix(first context.Context, path string, start *wire.FileChunk, end int64, allowGrowth bool) ([]byte, bool, string) {
	data := start.Data[:min(int64(len(start.Data)), end)]
	grew := start.Grew
	last := start
	for !last.EOF && int64(len(data)) < end && (!grew || allowGrowth) {
		offset := int64(len(data))
		c, code := s.read(first, path, offset, int(min(wire.MaxFileChunk, end-offset)))
		if code != "" {
			return nil, false, code
		}
		if !sameFile(last, c) || c.Size < last.Size || c.Size == last.Size && !sameRevision(last, c) {
			return nil, false, "changed"
		}
		grew = grew || c.Grew || c.Size > last.Size
		data = append(data, c.Data...)
		last = c
	}

	return data, grew, ""
}
