package api

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"io/fs"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

var shellTags = regexp.MustCompile(`(?i)<(?:script|link|img)\b[^>]*>`)
var shellAttributes = regexp.MustCompile(`(?i)(src|href|rel)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
var shellCSSURLs = regexp.MustCompile(`(?i)url\(\s*(?:"([^"]*)"|'([^']*)'|([^\s)]+))\s*\)|@import\s+(?:"([^"]*)"|'([^']*)')`)

// Start with the document and the worker that the paired production client
// registers before connecting. Follow shell references, not the dist inventory.
func coldShell(t *testing.T, dist fs.FS) []string {
	t.Helper()
	origin := &url.URL{Scheme: "https", Host: "hub.test"}
	paths := []string{"/", "/sw.js"}
	seen := map[string]bool{"/": true, "/sw.js": true}
	for i := 0; i < len(paths); i++ {
		name := assetFilename(paths[i])
		contents, err := fs.ReadFile(dist, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		base := origin.ResolveReference(&url.URL{Path: paths[i]})
		for _, ref := range shellReferences(t, name, contents) {
			if ref == "" || strings.HasPrefix(ref, "data:") {
				continue
			}
			target, err := base.Parse(ref)
			if err != nil {
				t.Fatalf("%s asset %q: %v", name, ref, err)
			}
			if target.Scheme != origin.Scheme || target.Host != origin.Host {
				continue
			}
			if !seen[target.Path] {
				paths = append(paths, target.Path)
				seen[target.Path] = true
			}
		}
	}
	return paths
}

func shellReferences(t *testing.T, name string, contents []byte) []string {
	t.Helper()
	var refs []string
	switch {
	case strings.HasSuffix(name, ".html"):
		for _, tag := range shellTags.FindAll(contents, -1) {
			attrs := map[string]string{}
			for _, attr := range shellAttributes.FindAllStringSubmatch(string(tag), -1) {
				attrs[strings.ToLower(attr[1])] = attr[2] + attr[3]
			}
			if src := attrs["src"]; src != "" {
				refs = append(refs, src)
			}
			switch attrs["rel"] {
			case "stylesheet", "icon", "apple-touch-icon", "manifest", "preload", "modulepreload":
				refs = append(refs, attrs["href"])
			}
		}
	case strings.HasSuffix(name, ".css"):
		for _, match := range shellCSSURLs.FindAllStringSubmatch(string(contents), -1) {
			refs = append(refs, strings.Join(match[1:], ""))
		}
	case strings.HasSuffix(name, ".webmanifest"):
		var manifest struct{ Icons []struct{ Src string } }
		if err := json.Unmarshal(contents, &manifest); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, icon := range manifest.Icons {
			refs = append(refs, icon.Src)
		}
	}
	return refs
}

func assetFilename(route string) string {
	if route == "/" {
		return "index.html"
	}
	return strings.TrimPrefix(route, "/")
}

func shellResponse(t *testing.T, server *Server, route, encoding string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest("GET", "https://hub.test"+route, nil)
	request.Header.Set("Accept-Encoding", encoding)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != 200 {
		t.Fatalf("%s served HTTP %d", route, response.Code)
	}
	return response
}

// Measured 103,861 gzip bytes on 2026-11-28 for the production Lit shell with staged gzip assets.
const coldAppGzipCap = 124_633

// Measured 346,012 served bytes on 2026-11-28 for the production Lit shell as built.
const coldAppServedCap = 415_214

func TestColdAppLoadBudget(t *testing.T) {
	dir := os.Getenv("NOCLIP_BUDGET_WEB_DIST")
	if dir == "" {
		if os.Getenv("TEST_SRCDIR") == "" {
			t.Skip("Bazel supplies the production Lit dist")
		}
		t.Fatal("missing Lit dist runfile")
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), dir)
	}
	dist := os.DirFS(dir)
	shipped := &Server{Assets: dist, PublicURL: "https://hub.test"}
	staged := fstest.MapFS{}
	withGzip := &Server{Assets: staged, PublicURL: "https://hub.test"}
	rawBytes, shippedBytes, gzipBytes, stagedCount := 0, 0, 0, 0
	for _, route := range coldShell(t, dist) {
		name := assetFilename(route)
		raw := shellResponse(t, shipped, route, "identity").Body.Bytes()
		served := shellResponse(t, shipped, route, "gzip")
		zipped := served.Body.Bytes()
		if served.Header().Get("Content-Encoding") != "gzip" {
			// The hub can serve precompressed siblings, but the build currently
			// contains none. Exercise the real gzip response using staged files.
			var body bytes.Buffer
			writer := gzip.NewWriter(&body)
			if _, err := writer.Write(raw); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			zipped = body.Bytes()
			stagedCount++
		}
		staged[name] = &fstest.MapFile{Data: raw}
		staged[name+".gz"] = &fstest.MapFile{Data: zipped}
		response := shellResponse(t, withGzip, route, "gzip")
		if response.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s did not serve its gzip representation", route)
		}
		sent := response.Body.Len()
		reader, err := gzip.NewReader(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(reader)
		reader.Close()
		if err != nil || !bytes.Equal(body, raw) {
			t.Fatalf("%s gzip round-trip: %v", route, err)
		}
		rawBytes += len(raw)
		shippedBytes += served.Body.Len()
		gzipBytes += sent
		t.Logf("%s identity=%d shipped=%d gzip=%d", route, len(raw), served.Body.Len(), sent)
	}
	t.Logf("cold shell: %d identity bytes, %d shipped bytes, %d gzip bytes (cap %d), %d staged gzip assets", rawBytes, shippedBytes, gzipBytes, coldAppGzipCap, stagedCount)
	if gzipBytes > coldAppGzipCap {
		t.Fatalf("cold shell sent %d gzip bytes, cap %d", gzipBytes, coldAppGzipCap)
	}
	if shippedBytes > coldAppServedCap {
		t.Fatalf("shipped cold shell sent %d bytes, cap %d", shippedBytes, coldAppServedCap)
	}
}
