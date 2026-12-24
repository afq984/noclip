package api

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var shellPrecache = regexp.MustCompile(`"(/assets/[^"]+)"`)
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
	case name == "sw.js":
		// What the worker precaches is fetched on the first load too.
		for _, match := range shellPrecache.FindAllSubmatch(contents, -1) {
			refs = append(refs, string(match[1]))
		}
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

// builtDist is the production Lit build.
func builtDist(t *testing.T) fs.FS {
	t.Helper()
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
	return os.DirFS(dir)
}

// The budget counts what coldShell finds, so every built file has to be found there, save the
// simulated hub, which a normal load mustn't fetch or carry.
func TestColdAppLoadBudgetLeavesOnlyTheMockOut(t *testing.T) {
	dist := builtDist(t)
	raw, err := fs.ReadFile(dist, "meta.json")
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Outputs map[string]struct {
			EntryPoint string
			Inputs     map[string]any
		}
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	cold := map[string]bool{}
	for _, route := range coldShell(t, dist) {
		cold[assetFilename(route)] = true
	}
	mocks := 0
	for output, built := range meta.Outputs {
		name := "assets/" + path.Base(output)
		if built.EntryPoint == "shared/mockhub.ts" {
			mocks++
			if cold[name] {
				t.Errorf("a normal load fetches %s, the simulated hub", name)
			}
			response := shellResponse(t, &Server{Assets: dist, PublicURL: "https://hub.test"}, "/"+name, "")
			if got := response.Header().Get("Cache-Control"); !strings.Contains(got, "immutable") {
				t.Errorf("%s Cache-Control = %q", name, got)
			}
			continue
		}
		if !cold[name] {
			t.Errorf("%s is built but not counted as part of the first load", name)
		}
		for input := range built.Inputs {
			if strings.Contains(path.Base(input), "mock") {
				t.Errorf("%s ships %s", name, input)
			}
		}
	}
	if mocks != 1 {
		t.Errorf("%d outputs of their own for the simulated hub, want 1", mocks)
	}
}

func assetFilename(route string) string {
	if route == "/" {
		return "index.html"
	}
	return strings.TrimPrefix(route, "/")
}

func shellResponse(t *testing.T, server *Server, route, encoding string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "https://hub.test"+route, nil)
	if encoding != "" {
		request.Header.Set("Accept-Encoding", encoding)
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("%s with Accept-Encoding %q served HTTP %d", route, encoding, response.Code)
	}
	return response
}

// The initial load's size doesn't matter much (owner, 2026-12-25: "don't over-engineer it"), so
// this only has to catch a big library added by accident.
// TestColdAppLoadBudgetLeavesOnlyTheMockOut keeps the simulated hub out, whatever the margin.
const coldAppGzipCap = 300_000

// The self-hosted Inter font files are a one-time, already-compressed download the service worker
// caches with the shell. A one-time download matters less than live traffic (owner, review comment
// C11), so they have their own cap rather than the gzip one. Measured 740,216 bytes for Inter 4.1's
// two variable WOFF2 files.
const coldFontCap = 762_423

func TestColdAppLoadBudget(t *testing.T) {
	dist := builtDist(t)
	server := &Server{Assets: dist, PublicURL: "https://hub.test"}
	contentTypes := map[string]string{
		".html":        "text/html",
		".js":          "text/javascript",
		".css":         "text/css",
		".webmanifest": "application/manifest+json",
		".svg":         "image/svg+xml",
	}
	rawBytes, gzipBytes, brotliBytes, fontBytes := 0, 0, 0, 0
	for _, route := range coldShell(t, dist) {
		name := assetFilename(route)
		raw, err := fs.ReadFile(dist, name)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Ext(name) == ".woff2" {
			response := shellResponse(t, server, route, "gzip, br")
			if got := response.Header().Get("Content-Type"); got != "font/woff2" {
				t.Fatalf("%s content type = %q, want font/woff2", route, got)
			}
			if !bytes.Equal(response.Body.Bytes(), raw) {
				t.Fatalf("%s body differs from the built font", route)
			}
			fontBytes += len(raw)
			t.Logf("%s font=%d", route, len(raw))
			continue
		}
		identity := shellResponse(t, server, route, "")
		if got := identity.Header().Get("Cache-Control"); strings.HasPrefix(route, "/assets/") && !strings.Contains(got, "immutable") {
			t.Errorf("%s Cache-Control = %q", route, got)
		}
		gzipResponse := shellResponse(t, server, route, "gzip")
		brotliResponse := shellResponse(t, server, route, "gzip, br")
		etags := map[string]bool{}
		for encoding, response := range map[string]*httptest.ResponseRecorder{
			"": identity, "gzip": gzipResponse, "br": brotliResponse,
		} {
			header := response.Header()
			if got := header.Get("Content-Encoding"); got != encoding {
				t.Fatalf("%s encoding = %q, want %q", route, got, encoding)
			}
			if got := header.Get("Vary"); got != "Accept-Encoding" {
				t.Fatalf("%s (%q) Vary = %q", route, encoding, got)
			}
			gotType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
			wantType := contentTypes[filepath.Ext(name)]
			isJavaScript := wantType == "text/javascript" && gotType == "application/javascript"
			if err != nil || (gotType != wantType && !isJavaScript) {
				t.Fatalf("%s (%q) content type = %q, want %q", route, encoding, header.Get("Content-Type"), wantType)
			}
			etag := header.Get("ETag")
			if etag == "" || etags[etag] {
				t.Fatalf("%s (%q) missing or shared ETag %q", route, encoding, etag)
			}
			etags[etag] = true
			if got := header.Get("Cache-Control"); got == "" || got != identity.Header().Get("Cache-Control") {
				t.Fatalf("%s (%q) Cache-Control = %q, identity has %q", route, encoding, got, identity.Header().Get("Cache-Control"))
			}
		}
		if !bytes.Equal(identity.Body.Bytes(), raw) {
			t.Fatalf("%s identity body differs from the built asset", route)
		}
		reader, err := gzip.NewReader(bytes.NewReader(gzipResponse.Body.Bytes()))
		if err != nil {
			t.Fatalf("%s: %v", route, err)
		}
		body, err := io.ReadAll(reader)
		reader.Close()
		if err != nil || !bytes.Equal(body, raw) {
			t.Fatalf("%s gzip round-trip: %v", route, err)
		}
		rawBytes += identity.Body.Len()
		gzipBytes += gzipResponse.Body.Len()
		brotliBytes += brotliResponse.Body.Len()
		t.Logf("%s identity=%d gzip=%d br=%d", route, identity.Body.Len(), gzipResponse.Body.Len(), brotliResponse.Body.Len())
	}
	t.Logf("cold shell: %d identity bytes, %d gzip bytes (cap %d), %d Brotli bytes, %d font bytes (cap %d)", rawBytes, gzipBytes, coldAppGzipCap, brotliBytes, fontBytes, coldFontCap)
	if gzipBytes > coldAppGzipCap {
		t.Fatalf("cold shell sent %d gzip bytes, cap %d", gzipBytes, coldAppGzipCap)
	}
	if fontBytes == 0 || fontBytes > coldFontCap {
		t.Fatalf("cold shell sent %d font bytes, want 1 to %d", fontBytes, coldFontCap)
	}
}
