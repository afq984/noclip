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
	// A slow browser keeps only a download open in the box. The picture's
	// deadline covers the entire read, independent of the browser's speed.
	switch {
	case picture:
		if data.Media == "" {
			out.Close()
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		data.Data, data.Error = out.ReadPicture(ctx)
		out.Close()
		cancel()
		if data.Error != "" {
			fileFailed(w, target, data)
			return
		}
		ctx = r.Context()
	case view:
		out.Close()
	default:
		defer out.Close()
	}
	deadline, limited := ctx.Deadline()
	control := http.NewResponseController(w)
	defer control.SetWriteDeadline(time.Time{})
	writeTurn := func() {
		until := time.Now().Add(30 * time.Second)
		if limited && deadline.Before(until) {
			until = deadline
		}
		control.SetWriteDeadline(until)
	}
	if view {
		writeTurn()
		writeFileText(w, r, data)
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
		if ctx.Err() != nil {
			panic(http.ErrAbortHandler)
		}
		writeTurn()
		piece := part[:min(len(part), coordapi.FileChunkSize)]
		n, err := w.Write(piece)
		if err != nil || n != len(piece) {
			panic(http.ErrAbortHandler)
		}
		left -= int64(n)
		if left == 0 {
			return
		}
		if err := control.Flush(); err != nil && err != http.ErrNotSupported {
			panic(http.ErrAbortHandler)
		}
		if n < len(part) {
			part = part[n:]
			continue
		}
		next, code := out.Next()
		if code != "" || len(next) == 0 || int64(len(next)) > left {
			panic(http.ErrAbortHandler)
		}
		part = next
	}
}
