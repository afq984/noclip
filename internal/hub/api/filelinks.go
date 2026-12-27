package api

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/fileview"
	"github.com/afq984/noclip/internal/hub/boxes"
)

const fileTicketLife = 10 * time.Minute

// A picture's address says which version of the file it is of, and stays the
// same for 12 to 24 hours, so that the browser can keep the picture. To an app
// that can fetch it, a text longer than inlineFile is left out of file.content:
// one message of 1 MiB holds up a slow connection until it gives up.
const (
	pictureFileLife = 24 * time.Hour
	inlineFile      = 32 << 10
)

// The host has no coordinator: the hub reads its files itself, under the name of
// its conversations. hostImage is the largest picture that is shown from there.
const (
	hostMachine = "box:" + launch.HostID
	hostImage   = 10 << 20
)

// readsItself says that the hub reads the files of machine: the host agents',
// and this computer's, whose conversations it reads too, while no coordinator
// is linked for it and host agents are on.
func (s *Server) readsItself(machine string) bool {
	if machine != "local" {
		return machine == hostMachine
	}
	_, linked := s.Coords.Get(machine)
	return !linked && s.Boxes != nil && s.Boxes.Files != nil
}

// imageLimit is the largest picture of a machine's that is served as one.
func (s *Server) imageLimit(machine string) int64 {
	if s.readsItself(machine) {
		return hostImage
	}
	return coordapi.FilePreviewLimit
}

// readHostFile is readLinkedFile for the host. A folder and a file that the user
// may not read are told apart.
func (s *Server) readHostFile(ctx context.Context, path string, offset *int64) coordapi.FileContents {
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	done := make(chan coordapi.FileContents, 1)
	// A read that hangs in the kernel keeps its place in the pool until it ends.
	go func() {
		done <- s.Boxes.Files.Read(call, path, func(ctx context.Context) (coordapi.FileContents, error) {
			data, err := fileview.Open(ctx, coordapi.FileRead{Path: path, Offset: offset}, hostImage)
			if errors.Is(err, os.ErrPermission) {
				return coordapi.FileContents{Error: "denied"}, nil
			}
			if err != nil {
				if info, stat := os.Stat(path); stat == nil && info.IsDir() {
					return coordapi.FileContents{Error: "folder"}, nil
				}
			}
			return data, err
		})
	}()
	select {
	case data := <-done:
		return data
	case <-call.Done():
		return coordapi.FileContents{Error: "unreadable", Reason: "the file could not be read in time"}
	}
}

type fileTarget struct {
	Machine string `json:"m"`
	Path    string `json:"path"`
}

func (target fileTarget) valid() bool {
	return (!target.inBox() || validBoxPath(target.Path)) && target.Machine != "" && len(target.Machine) <= 512 && filepath.IsAbs(target.Path) &&
		len(target.Path) <= 4096 && !strings.ContainsRune(target.Path, 0)
}

func (target fileTarget) binding() string {
	raw, _ := json.Marshal(target)
	return string(raw)
}

func (s *Server) readLinkedFile(ctx context.Context, target fileTarget, offset *int64) coordapi.FileContents {
	if target.inBox() {
		return coordapi.FileContents{Error: "box_offline"}
	}
	if s.readsItself(target.Machine) {
		if s.Boxes == nil || s.Boxes.Files == nil {
			return coordapi.FileContents{Error: "offline"}
		}
		return s.readHostFile(ctx, target.Path, offset)
	}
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
	return x.fileTicket(target, "")
}
func (x *connection) fileTicket(target fileTarget, version string) (string, int64) {
	now := time.Now()
	expires := now.Add(fileTicketLife).Truncate(time.Second)
	binding := target.binding()
	query := url.Values{"m": {target.Machine}, "path": {target.Path}}
	if version != "" {
		binding += "\x00" + version
		query.Set("v", version)
	}
	query.Set("t", x.s.blobToken("file", binding, x.device, expires, ""))
	return "/v1/file?" + query.Encode(), expires.Sub(now).Milliseconds()
}

func (x *connection) linkedFileTicket(id string, req map[string]json.RawMessage) {
	target := fileTarget{get[string](req, "m"), get[string](req, "path")}
	if !target.valid() {
		x.err(id, "bad_request")
		return
	}
	download, ttl := x.fileDownloadTicket(target)
	if v := get[string](req, "v"); target.inBox() && v != "" {
		if !imageVersion.MatchString(v) {
			x.err(id, "bad_request")
			return
		}
		download, ttl = x.pictureFileTicket(target, v)
	}
	x.reply(id, map[string]any{"t": "file.ticket", "download": download, "downloadTTL": ttl}, 0)
}

func (x *connection) openLinkedFile(id string, req map[string]json.RawMessage) {
	target := fileTarget{get[string](req, "m"), get[string](req, "path")}
	if !target.valid() {
		x.err(id, "bad_request")
		return
	}
	var data coordapi.FileContents
	var version string
	if target.inBox() {
		out, _ := x.s.boxFile(x.ctx, target, boxes.FileRequest{})
		if out.Close != nil {
			out.Close()
		}
		data, version = out.File, out.Version
	} else {
		data = x.s.readLinkedFile(x.ctx, target, nil)
		version = fileVersion(data)
	}
	result := map[string]any{"t": "file.content"}
	if data.Error == "" && data.Kind != "unknown_large" {
		download, ttl := x.fileDownloadTicket(target)
		if data.Kind == "image" {
			download, ttl = x.pictureFileTicket(target, version)
			data.Revision = nil // the address has what of it matters
		}
		result["download"], result["downloadTTL"] = download, ttl
		if get[bool](req, "fetch") && len(data.Data) > inlineFile {
			if data.Kind == "text" {
				if target.inBox() {
					download, _ = x.fileTicket(target, version)
				}
				result["content"] = download + "&view=1"
			}
			data.Data = nil
		}
	}
	result["file"] = data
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
	binding, life, version := target.binding(), fileTicketLife, query.Get("v")
	view := query.Get("view")
	if target.inBox() && !validBoxView(version, view) || !target.inBox() && version != "" && view != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if version != "" {
		binding = binding + "\x00" + version
		if view == "" {
			life = pictureFileLife
		}
	}
	if _, ok := s.validBlobToken(ctx, query.Get("t"), "file", binding, "", life); !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if target.inBox() {
		s.serveBoxFile(w, r, target, version, view == "1")
		return
	}
	if view == "1" {
		s.serveFileView(w, r, target)
		return
	}
	offset := int64(0)
	first := s.readLinkedFile(ctx, target, &offset)
	if first.Error != "" || first.Revision == nil {
		fileFailed(w, target, first)
		return
	}
	// The long life of a picture's address is for that version alone.
	held := first
	if strings.Count(version, ".") == 1 { // an older coordinator told no revision
		held.Revision = nil
	}
	if version != "" && version != fileVersion(held) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if !validFileChunk(first, first, 0) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	media := "application/octet-stream"
	switch first.Media {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		if first.Size <= s.imageLimit(target.Machine) {
			media = first.Media
		}
	}
	imageView := r.Header.Get("Sec-Fetch-Dest") == "image"
	if imageView && media == "application/octet-stream" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	h := w.Header()
	if version != "" && imageView && media != "application/octet-stream" {
		h.Set("Cache-Control", "private, max-age=86400, immutable")
		h.Set("Vary", "Sec-Fetch-Dest") // a download has another name header
	}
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

// fileVersion names what a file held, as far as its time and size tell, and its
// inode and change time where they are known: a copy can keep the other two.
func fileVersion(data coordapi.FileContents) string {
	version := strconv.FormatInt(data.Modified, 10) + "." + strconv.FormatInt(data.Size, 10)
	if r := data.Revision; r != nil {
		version += "." + strconv.FormatUint(r.Inode, 10) + "." + strconv.FormatInt(r.ChangedNS, 10)
	}
	return version
}

// pictureFileTicket is the address of this version of a picture.
func (x *connection) pictureFileTicket(target fileTarget, version string) (string, int64) {
	now := time.Now()
	expires := now.Truncate(pictureFileLife / 2).Add(pictureFileLife)
	token := x.s.blobToken("file", target.binding()+"\x00"+version, x.device, expires, "")
	query := url.Values{"m": {target.Machine}, "path": {target.Path}, "v": {version}, "t": {token}}
	return "/v1/file?" + query.Encode(), expires.Sub(now).Milliseconds()
}

// fileFailed answers a request for a file that couldn't be read.
func fileFailed(w http.ResponseWriter, target fileTarget, data coordapi.FileContents) {
	status := http.StatusUnprocessableEntity
	switch data.Error {
	case "too_large":
		http.Error(w, data.Reason, http.StatusRequestEntityTooLarge)
		return
	case "read_pending":
		http.Error(w, data.Reason, http.StatusServiceUnavailable)
		return
	case "busy":
		http.Error(w, "Too many files are being read on "+target.Machine+". Try again shortly.", http.StatusServiceUnavailable)
		return
	case "box_downloading":
		http.Error(w, "Another file from this box is being downloaded. Try again when it's done.", http.StatusServiceUnavailable)
		return
	case "downloads_full":
		http.Error(w, "Three files are being downloaded. Try again when one is done.", http.StatusServiceUnavailable)
		return
	case "changed":
		status = http.StatusConflict
	case "box_offline", "box_old", "timeout", "offline":
		status = http.StatusServiceUnavailable
	case "gone":
		status = http.StatusNotFound
	case "denied":
		status = http.StatusForbidden
	}
	w.WriteHeader(status)
}

// serveFileView serves what file.content would hold of a text, compressed.
func (s *Server) serveFileView(w http.ResponseWriter, r *http.Request, target fileTarget) {
	data := s.readLinkedFile(r.Context(), target, nil)
	switch {
	case data.Error != "":
		fileFailed(w, target, data)
		return
	case data.Kind == "large" || data.Kind == "unknown_large":
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	case data.Kind != "text":
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	writeFileText(w, r, data)
}
func writeFileText(w http.ResponseWriter, r *http.Request, data coordapi.FileContents) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Vary", "Accept-Encoding")
	if !acceptsEncoding(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Length", strconv.Itoa(len(data.Data)))
		w.Write(data.Data)
		return
	}
	h.Set("Content-Encoding", "gzip")
	z := gzip.NewWriter(w)
	_, err := z.Write(data.Data)
	if err == nil {
		err = z.Close()
	}
	if err != nil {
		// As a download's: what is cut short mustn't pass for the whole text.
		panic(http.ErrAbortHandler)
	}
}
