package api

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A content hash in a file's name: hexadecimal, or the eight base32 characters esbuild writes.
var hashedAsset = regexp.MustCompile(`[.-]([0-9a-fA-F]{8,}|[A-Z2-7]{8})[.-]`)

func (s *Server) assets(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.WriteHeader(405)
		return
	}
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name == "" || name == "." {
		name = "index.html"
	}
	if !fs.ValidPath(name) {
		http.NotFound(w, r)
		return
	}
	original := name
	data, e := fs.ReadFile(s.Assets, name)
	appRoute := false
	if e != nil && r.Method == "GET" && !strings.HasPrefix(name, "v1/") && name != "v1" &&
		!strings.HasPrefix(name, "assets/") && name != "assets" && path.Ext(name) == "" && acceptsHTML(r.Header.Get("Accept")) {
		name, original = "index.html", "index.html"
		data, e = fs.ReadFile(s.Assets, name)
		appRoute = true
	}
	if e != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Vary", "Accept-Encoding")
	for _, encoding := range []struct{ name, extension string }{{"br", ".br"}, {"gzip", ".gz"}} {
		if acceptsEncoding(r.Header.Get("Accept-Encoding"), encoding.name) {
			if compressed, e := fs.ReadFile(s.Assets, name+encoding.extension); e == nil {
				data = compressed
				w.Header().Set("Content-Encoding", encoding.name)
				break
			}
		}
	}
	ext := path.Ext(original)
	contentType := mime.TypeByExtension(ext)
	if ext == ".webmanifest" {
		contentType = "application/manifest+json"
	}
	w.Header().Set("Content-Type", contentType)
	hash := sha256.Sum256(data)
	w.Header().Set("ETag", fmt.Sprintf(`"%x"`, hash[:16]))
	if appRoute {
		w.Header().Set("Cache-Control", "no-store")
	} else if strings.HasPrefix(original, "assets/") && hashedAsset.MatchString(original) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, original, time.Time{}, bytes.NewReader(data))
}
func acceptsHTML(header string) bool {
	for _, value := range strings.Split(header, ",") {
		media, params, err := mime.ParseMediaType(strings.TrimSpace(value))
		if err == nil && media == "text/html" {
			if q, ok := params["q"]; ok {
				quality, err := strconv.ParseFloat(q, 64)
				if err != nil || quality <= 0 || quality > 1 {
					continue
				}
			}
			return true
		}
	}
	return false
}
func acceptsEncoding(header, name string) bool {
	for _, part := range strings.Split(header, ",") {
		bits := strings.Split(strings.TrimSpace(part), ";")
		if bits[0] != name {
			continue
		}
		disabled := false
		for _, v := range bits[1:] {
			v = strings.TrimSpace(v)
			if v == "q=0" || v == "q=0.0" || v == "q=0.00" || v == "q=0.000" {
				disabled = true
			}
		}
		return !disabled
	}
	return false
}
