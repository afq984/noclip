// Package blob validates and strips uploaded image containers without decoding pixels.
package blob

import (
	"bytes"
	"errors"
	"image"
	_ "image/gif"  // for DecodeConfig
	_ "image/jpeg" // for DecodeConfig
	_ "image/png"  // for DecodeConfig
	"net/http"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

var (
	ErrType = errors.New("bad_type")
	ErrSize = errors.New("too_large")
)

type Image struct {
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
	Frames int `json:"frames,omitempty"`
}

type Limits struct {
	Image      int64 `json:"imageBytes"`
	Text       int64 `json:"textBytes"`
	Message    int64 `json:"messageBytes"`
	Store      int64 `json:"storeBytes"`
	PerMessage int   `json:"perMessage"`
}

// OrDefault is l, or the default limits where none were set.
func (l Limits) OrDefault() Limits {
	if l == (Limits{}) {
		return DefaultLimits()
	}
	return l
}

func DefaultLimits() Limits {
	return Limits{10 << 20, 1 << 20, 20 << 20, 2048 << 20, 10}
}

type Processor func([]byte) ([]byte, Image, error)

func SniffImage(data []byte) (string, Processor) {
	switch {
	case bytes.HasPrefix(data, pngSignature):
		return "image/png", PNG
	case bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}):
		return "image/jpeg", JPEG
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif", GIF
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp", WebP
	}
	return "", nil
}

// Size is the pixel size of a picture that SniffImage knows, from its start.
func Size(head []byte) (width, height int, ok bool) {
	switch media, _ := SniffImage(head); media {
	case "":
		return 0, 0, false
	case "image/webp":
		if len(head) < 30 {
			return 0, 0, false
		}
		kind, p := string(head[12:16]), head[20:]
		if kind == "VP8X" { // the canvas
			return triple(p[4:]) + 1, triple(p[7:]) + 1, true
		}
		width, height, _ = webpDimensions(kind, p)
		return width, height, width > 0 && height > 0
	}
	c, _, err := image.DecodeConfig(bytes.NewReader(head))
	return c.Width, c.Height, err == nil
}

func Sniff(name string, data []byte) (string, Processor) {
	if media, process := SniffImage(data); process != nil {
		return media, process
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", nil
	}
	ext := strings.ToLower(filepath.Ext(name))
	// Refuse SVG even when there is no XML header or a misleading extension.
	lower := bytes.ToLower(data)
	if ext == ".svg" || ext == ".svgz" || bytes.Contains(lower, []byte("<svg")) ||
		(len(data) >= 12 && string(data[4:8]) == "ftyp") {
		return "", nil
	}
	switch ext {
	case ".txt", ".log", ".md", ".csv", ".tsv", ".json", ".jsonl", ".yaml", ".yml", ".toml",
		".go", ".rs", ".py", ".rb", ".js", ".ts", ".jsx", ".tsx", ".java", ".kt", ".c", ".h",
		".cpp", ".hpp", ".cs", ".sh", ".bash", ".zsh", ".sql", ".xml", ".css", ".html",
		".diff", ".patch", ".har", ".ini", ".conf", ".lua", ".swift", ".r", ".php":
		return "text/plain", nil
	}
	if len(data) == 0 || strings.HasPrefix(http.DetectContentType(data), "text/plain") {
		return "text/plain", nil
	}
	return "", nil
}

func CleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' {
			return -1
		}
		return r
	}, name)
	name = strings.TrimLeft(name, ".-")
	if len(name) > 120 {
		ext := filepath.Ext(name)
		if len(ext) >= 120 {
			ext = ""
		}
		end := 120 - len(ext)
		for !utf8.RuneStart(name[end]) {
			end--
		}
		name = name[:end] + ext
	}
	if name == "" {
		return "file"
	}
	return name
}

func (i *Image) canvas(width, height int) error {
	if width < 1 || height < 1 {
		return ErrType
	}
	if width > 8192 || height > 8192 || int64(width)*int64(height) > 40_000_000 {
		return ErrSize
	}
	i.Width, i.Height = width, height
	return nil
}

func (i *Image) frame(x, y, width, height int, area *int64) error {
	if width < 1 || height < 1 || x > i.Width-width || y > i.Height-height {
		return ErrType
	}
	i.Frames++
	*area += int64(width) * int64(height)
	if i.Frames > 500 || *area > 200_000_000 {
		return ErrSize
	}
	return nil
}
