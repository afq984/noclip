package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
)

const fileTicketLife = 10 * time.Minute

type fileTarget struct {
	Machine string `json:"m"`
	Path    string `json:"path"`
}

func (target fileTarget) valid() bool {
	return target.Machine != "" && len(target.Machine) <= 512 && filepath.IsAbs(target.Path) &&
		len(target.Path) <= 4096 && !strings.ContainsRune(target.Path, 0)
}

func (target fileTarget) binding() string {
	raw, _ := json.Marshal(target)
	return string(raw)
}

func (s *Server) readLinkedFile(ctx context.Context, target fileTarget, offset *int64) coordapi.FileContents {
	coord, ok := s.Coords.Get(target.Machine)
	if !ok {
		return coordapi.FileContents{Error: "offline"}
	}
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var data coordapi.FileContents
	if err := coord.Call(call, "files.read", coordapi.FileRead{Path: target.Path, Offset: offset}, &data); err != nil {
		if _, online := s.Coords.Get(target.Machine); !online {
			return coordapi.FileContents{Error: "offline"}
		}
		return coordapi.FileContents{Error: "unreadable", Reason: "coordinator could not read the file"}
	}
	return data
}

func (x *connection) fileDownloadURL(target fileTarget) string {
	token := x.s.blobToken("file", target.binding(), x.device, time.Now().Add(fileTicketLife), "")
	query := url.Values{"m": {target.Machine}, "path": {target.Path}, "t": {token}}
	return "/v1/file?" + query.Encode()
}

func (x *connection) linkedFileTicket(id string, req map[string]json.RawMessage) {
	target := fileTarget{get[string](req, "m"), get[string](req, "path")}
	if !target.valid() {
		x.err(id, "bad_request")
		return
	}
	x.reply(id, map[string]any{"t": "file.ticket", "download": x.fileDownloadURL(target)}, 0)
}

func (x *connection) openLinkedFile(id string, req map[string]json.RawMessage) {
	target := fileTarget{get[string](req, "m"), get[string](req, "path")}
	if !target.valid() {
		x.err(id, "bad_request")
		return
	}
	data := x.s.readLinkedFile(x.ctx, target, nil)
	result := map[string]any{"t": "file.content", "file": data}
	if data.Error == "" {
		result["download"] = x.fileDownloadURL(target)
	}
	x.reply(id, result, 0)
}

func (s *Server) serveLinkedFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	query := r.URL.Query()
	target := fileTarget{query.Get("m"), query.Get("path")}
	if !target.valid() {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	if _, ok := s.validBlobToken(ctx, query.Get("t"), "file", target.binding(), "", fileTicketLife); !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	offset := int64(0)
	first := s.readLinkedFile(ctx, target, &offset)
	if first.Error != "" || first.Revision == nil {
		status := http.StatusUnprocessableEntity
		switch first.Error {
		case "too_large":
			http.Error(w, first.Reason, http.StatusRequestEntityTooLarge)
			return
		case "offline":
			status = http.StatusServiceUnavailable
		case "gone":
			status = http.StatusNotFound
		}
		w.WriteHeader(status)
		return
	}
	if first.Whole && (first.Size > coordapi.FileUnknownSizeDownloadLimit || int64(len(first.Data)) != first.Size) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	media := "application/octet-stream"
	switch first.Media {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		if first.Size <= coordapi.FilePreviewLimit {
			media = first.Media
		}
	}
	imageView := r.Header.Get("Sec-Fetch-Dest") == "image"
	if imageView && media == "application/octet-stream" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Content-Type", media)
	if !imageView {
		h.Set("Content-Disposition", attachmentDisposition(filepath.Base(target.Path)))
	}
	h.Set("Content-Length", strconv.FormatInt(first.Size, 10))
	chunk := first
	for {
		expected := min(first.Size-offset, coordapi.FileChunkSize)
		if first.Whole && offset == 0 {
			expected = first.Size
		}
		if chunk.Error != "" || chunk.Revision == nil || *chunk.Revision != *first.Revision ||
			chunk.Size != first.Size || int64(len(chunk.Data)) != expected {
			// A short response with a Content-Length is a failed download.
			if offset == 0 {
				h.Del("Content-Length")
				h.Del("Content-Disposition")
				w.WriteHeader(http.StatusConflict)
			}
			return
		}
		n, err := w.Write(chunk.Data)
		offset += int64(n)
		if err != nil || n != len(chunk.Data) || offset == first.Size {
			return
		}
		if err := http.NewResponseController(w).Flush(); err != nil && err != http.ErrNotSupported {
			return
		}
		chunk = s.readLinkedFile(ctx, target, &offset)
	}
}
