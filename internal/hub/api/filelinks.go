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

func (x *connection) fileDownloadTicket(target fileTarget) (string, int64) {
	now := time.Now()
	expires := now.Add(fileTicketLife).Truncate(time.Second)
	token := x.s.blobToken("file", target.binding(), x.device, expires, "")
	query := url.Values{"m": {target.Machine}, "path": {target.Path}, "t": {token}}
	return "/v1/file?" + query.Encode(), expires.Sub(now).Milliseconds()
}

func (x *connection) linkedFileTicket(id string, req map[string]json.RawMessage) {
	target := fileTarget{get[string](req, "m"), get[string](req, "path")}
	if !target.valid() {
		x.err(id, "bad_request")
		return
	}
	download, ttl := x.fileDownloadTicket(target)
	x.reply(id, map[string]any{"t": "file.ticket", "download": download, "downloadTTL": ttl}, 0)
}

func (x *connection) openLinkedFile(id string, req map[string]json.RawMessage) {
	target := fileTarget{get[string](req, "m"), get[string](req, "path")}
	if !target.valid() {
		x.err(id, "bad_request")
		return
	}
	data := x.s.readLinkedFile(x.ctx, target, nil)
	result := map[string]any{"t": "file.content", "file": data}
	if data.Error == "" && data.Kind != "unknown_large" {
		result["download"], result["downloadTTL"] = x.fileDownloadTicket(target)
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
		case "read_pending":
			http.Error(w, first.Reason, http.StatusServiceUnavailable)
			return
		case "busy":
			http.Error(w, "Too many files are being read on "+target.Machine+". Try again shortly.", http.StatusServiceUnavailable)
			return
		case "offline":
			status = http.StatusServiceUnavailable
		case "gone":
			status = http.StatusNotFound
		}
		w.WriteHeader(status)
		return
	}
	if !validFileChunk(first, first, 0) {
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
	// The first read can establish a complete body. After a partial chunk,
	// st_size is only an upper bound, since virtual files may reach EOF early.
	if first.Whole || first.EOF || int64(len(first.Data)) == first.Size {
		h.Set("Content-Length", strconv.Itoa(len(first.Data)))
	}
	chunk := first
	for {
		n, err := w.Write(chunk.Data)
		offset += int64(n)
		if err != nil || n != len(chunk.Data) || chunk.EOF || offset == first.Size {
			return
		}
		if err := http.NewResponseController(w).Flush(); err != nil && err != http.ErrNotSupported {
			return
		}
		chunk = s.readLinkedFile(ctx, target, &offset)
		if !validFileChunk(first, chunk, offset) {
			// An invalid continuation must abort a chunked HTTP response so it
			// cannot be mistaken for a successful short read.
			panic(http.ErrAbortHandler)
		}
	}
}

func validFileChunk(first, chunk coordapi.FileContents, offset int64) bool {
	if chunk.Error != "" || chunk.Revision == nil || *chunk.Revision != *first.Revision ||
		chunk.Size != first.Size || chunk.Size < offset {
		return false
	}
	n := int64(len(chunk.Data))
	if chunk.Whole {
		return offset == 0 && !chunk.EOF && n == chunk.Size && n <= coordapi.FileUnknownSizeDownloadLimit
	}
	expected := min(chunk.Size-offset, coordapi.FileChunkSize)
	return n == expected || chunk.EOF && n < expected
}
