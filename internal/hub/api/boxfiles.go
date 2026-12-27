package api

import (
	"context"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub/boxes"
)

func (target fileTarget) inBox() bool {
	return target.Machine != hostMachine && strings.HasPrefix(target.Machine, "box:")
}

func (s *Server) boxFile(ctx context.Context, target fileTarget, q boxes.FileRequest) (boxes.FileResult, string) {
	id := strings.TrimPrefix(target.Machine, "box:")
	b, ok := s.State.ListedBox(id)
	if !ok || !launch.ValidID(id) || id == launch.HostID || s.Boxes == nil || s.Boxes.Off != "" || s.Boxes.FileOut == nil || boxState(b) != "running" {
		return boxes.FileResult{File: coordapi.FileContents{Error: "box_offline"}}, b.Label
	}
	q.Path = target.Path
	return s.Boxes.FileOut(ctx, id, q), b.Label
}

func (s *Server) listedFile(machine string) bool {
	if machine == hostMachine {
		return true
	}
	id, box := strings.CutPrefix(machine, "box:")
	if !box || !launch.ValidID(id) || s.Boxes == nil || s.Boxes.FileOut == nil {
		return false
	}
	_, ok := s.State.ListedBox(id)
	return ok
}

var imageVersion = regexp.MustCompile(`^i\.[a-f0-9]{64}\.[a-f0-9]{64}$`)

func validBoxView(version, view string) bool {
	if view == "1" {
		return strings.HasPrefix(version, "t.")
	}
	return view == "" && (version == "" || imageVersion.MatchString(version))
}

func validBoxPath(path string) bool { return (wire.Request{Path: path}).ValidFile() }

func (s *Server) serveBoxFile(w http.ResponseWriter, r *http.Request, target fileTarget, version string, view bool) {
	picture := !view && r.Header.Get("Sec-Fetch-Dest") == "image"
	limit := time.Hour
	if picture || view {
		release, code := s.previews.Take(r.Context(), target.Machine)
		if code != "" {
			fileFailed(w, target, coordapi.FileContents{Error: code})
			return
		}
		defer release()
		limit = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), limit)
	defer cancel()
	out, label := s.boxFile(ctx, target, boxes.FileRequest{Download: !view && !picture, Picture: picture, Version: version})
	data := out.File
	if data.Error != "" {
		fileFailed(w, target, data)
		return
	}
	// Only a download keeps the box connection while sending. A fetched
	// text is already complete. Finish a picture under the same read limit.
	if picture || view {
		if picture {
			if data.Media == "" {
				out.Close()
				w.WriteHeader(http.StatusUnsupportedMediaType)
				return
			}
			data.Data, data.Error = out.ReadPicture(ctx)
		}
		out.Close()
		if data.Error == "" && ctx.Err() != nil {
			data.Error = "timeout"
		}
		cancel()
		if data.Error != "" {
			fileFailed(w, target, data)
			return
		}
		ctx = r.Context()
	} else {
		defer out.Close()
	}

	body := boxFileWriter{w, http.NewResponseController(w), ctx}
	defer body.control.SetWriteDeadline(time.Time{})
	if view {
		writeFileText(body, r, data)
		body.flush()
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Content-Length", strconv.FormatInt(data.Size, 10))
	if data.Media != "" {
		h.Set("Content-Type", data.Media)
	} else {
		h.Set("Content-Type", "application/octet-stream")
	}
	if !picture {
		h.Set("Content-Disposition", attachmentDisposition("Box "+label+" - "+filepath.Base(target.Path)))
	} else if version != "" {
		h.Set("Cache-Control", "private, max-age=86400, immutable")
		h.Set("Vary", "Sec-Fetch-Dest")
	}
	for part, left := data.Data, data.Size; ; {
		body.Write(part)
		body.flush()
		left -= int64(len(part))
		if left == 0 {
			return
		}
		next, code := out.Next()
		if code != "" || len(next) == 0 || int64(len(next)) > left {
			panic(http.ErrAbortHandler)
		}
		part = next
	}
}

// Limit writes below the gzip writer too, so progress on a slow connection
// renews the deadline for plain text, compressed text and pictures alike.
type boxFileWriter struct {
	http.ResponseWriter
	control *http.ResponseController
	ctx     context.Context
}

func (w boxFileWriter) writeTurn() {
	if w.ctx.Err() != nil {
		panic(http.ErrAbortHandler)
	}
	until := time.Now().Add(30 * time.Second)
	if deadline, ok := w.ctx.Deadline(); ok && deadline.Before(until) {
		until = deadline
	}
	w.control.SetWriteDeadline(until)
}

func (w boxFileWriter) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		w.writeTurn()
		piece := p[:min(len(p), coordapi.FileChunkSize)]
		n, err := w.ResponseWriter.Write(piece)
		if err != nil || n != len(piece) {
			panic(http.ErrAbortHandler)
		}
		p = p[n:]
	}
	return total, nil
}

func (w boxFileWriter) flush() {
	w.writeTurn()
	if err := w.control.Flush(); err != nil && err != http.ErrNotSupported {
		panic(http.ErrAbortHandler)
	}
}
