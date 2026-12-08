// Package filelink defines the file links accepted in agent chat.
package filelink

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Position struct {
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	EndLine int    `json:"endLine,omitempty"`
	Heading string `json:"heading,omitempty"`
}

type Record struct {
	Occurrence int    `json:"occurrence"`
	Digest     string `json:"digest"`
	Machine    string `json:"machine"`
	Path       string `json:"path"`
	Position
}

// Digest binds a record to one source range and destination in the display body.
func (o Occurrence) Digest() string {
	hash := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%s", o.Start, o.End, o.Target)))
	return hex.EncodeToString(hash[:])
}

var (
	scheme        = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
	nonFileScheme = regexp.MustCompile(`(?i)^(?:https?|mailto|data|javascript|vbscript):`)
	suffix        = regexp.MustCompile(`:([0-9]+)(?::([0-9]+))?$`)
	hashLine      = regexp.MustCompile(`^L([0-9]+)(?:-L([0-9]+))?$`)
)

func IsFile(target string) bool {
	if nonFileScheme.MatchString(target) || target == "" || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "//") ||
		strings.HasPrefix(target, `\`) || strings.HasPrefix(target, `/\`) {
		return false
	}
	if len(target) >= 5 && strings.EqualFold(target[:5], "file:") {
		return true
	}
	path, _, _ := strings.Cut(target, "#")
	path, _, _ = strings.Cut(path, "?")
	if scheme.MatchString(target) {
		pos := suffix.FindStringIndex(path)
		return pos != nil && !scheme.MatchString(path[:pos[0]])
	}
	return true
}

// Resolve splits the written delimiters before decoding the path and fragment once.
// On failure, path is the attempted path if it could be determined.
func Resolve(target, cwd, home string) (path string, pos Position, err error) {
	pathText, fragment, hasFragment := strings.Cut(target, "#")
	pathText, _, query := strings.Cut(pathText, "?")
	query = query || strings.Contains(fragment, "?")
	if len(pathText) >= 5 && strings.EqualFold(pathText[:5], "file:") {
		pathText = pathText[5:]
		if strings.HasPrefix(pathText, "//") {
			authority, rest, found := strings.Cut(pathText[2:], "/")
			if !found || authority != "" && strings.ToLower(authority) != "localhost" {
				return "", pos, errors.New("file URL must have an absolute path and an empty or localhost authority")
			}
			pathText = "/" + rest
		}
		if !strings.HasPrefix(pathText, "/") {
			return "", pos, errors.New("file: requires an absolute path; drop file: for a relative path")
		}
	}
	if !hasFragment {
		if match := suffix.FindStringSubmatchIndex(pathText); match != nil {
			pos.Line, err = number(pathText[match[2]:match[3]])
			if err == nil && match[4] >= 0 {
				pos.Column, err = number(pathText[match[4]:match[5]])
			}
			pathText = pathText[:match[0]]
		}
	}
	decoded, pathErr := unescape(pathText)
	if pathErr != nil {
		return "", pos, pathErr
	}
	// Only a written ~/ is expansion syntax. Preserve components such as
	// symlink/../file, whose kernel resolution can differ from lexical cleaning.
	switch {
	case decoded == "":
		return "", pos, errors.New("empty path")
	case strings.HasPrefix(pathText, "~/"):
		if !filepath.IsAbs(home) {
			return "", pos, errors.New("the command has no absolute home directory")
		}
		path = appendPath(home, decoded[2:])
	case filepath.IsAbs(decoded):
		path = decoded
	case filepath.IsAbs(cwd):
		path = appendPath(cwd, decoded)
	default:
		return "", pos, errors.New("the command has no absolute working directory")
	}
	if query {
		return path, pos, errors.New("file link queries are reserved; write %3F for a literal question mark")
	}
	if err != nil || !hasFragment {
		return path, pos, err
	}
	if match := hashLine.FindStringSubmatch(fragment); match != nil {
		pos.Line, err = number(match[1])
		if err == nil && match[2] != "" {
			pos.EndLine, err = number(match[2])
			if err == nil && pos.EndLine < pos.Line {
				err = errors.New("line range ends before it starts")
			}
		}
		return path, pos, err
	}
	pos.Heading, err = unescape(fragment)
	if err == nil && pos.Heading == "" {
		err = errors.New("empty heading fragment")
	}
	return path, pos, err
}

func appendPath(dir, name string) string {
	return strings.TrimRight(dir, "/") + "/" + name
}

func number(raw string) (int, error) {
	n, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || n <= 0 {
		return 0, errors.New("line and column numbers must be positive 32-bit integers")
	}
	return int(n), nil
}

func unescape(raw string) (string, error) {
	s, err := url.PathUnescape(raw)
	if err != nil {
		return "", errors.New("malformed percent escape")
	}
	if !utf8.ValidString(s) {
		return "", errors.New("path and heading must be valid UTF-8")
	}
	if strings.ContainsFunc(s, unicode.IsControl) {
		return "", errors.New("control character in file link")
	}
	return s, nil
}
