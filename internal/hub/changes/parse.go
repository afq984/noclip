package changes

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/transcript"
)

const maxFiles = 500

// Parse reads a presentation for display. The original bytes, including
// any git show message before the first file, stay with the caller.
func Parse(raw []byte) ([]transcript.FileDiff, error) {
	if len(raw) > msgwire.MaxDiff {
		return nil, errors.New("diff over 1 MiB: present the change in parts")
	}
	p := patch{rest: string(raw)}
	var files []transcript.FileDiff
	// jj prints names verbatim. A newline in one can manufacture whole
	// file sections between the two occurrences of the name.
	seen := map[string]string{}
	record := func(path, op string) bool {
		prior := seen[path]
		seen[path] = op
		return prior == "" || prior == "delete" && op == "add"
	}
	for p.rest != "" {
		line := p.pop()
		if line == "" {
			continue
		}
		var f transcript.FileDiff
		var err error
		switch {
		case strings.HasPrefix(line, "@@ "), strings.HasPrefix(line, "* Unmerged path "), strings.HasPrefix(line, "Only in "):
			return nil, errors.New("incomplete diff: present all changed files with their headers")
		case recursiveDiff(line):
			if !strings.HasPrefix(p.rest, "--- ") && !strings.HasPrefix(p.rest, "Binary files ") {
				return nil, malformed
			}
			continue
		case strings.HasPrefix(line, "diff --git "):
			err = p.git(&f, line[len("diff --git "):])
			if err == nil && (f.Op != "copy" && !record(f.Path, f.Op) || f.MoveTo != "" && !record(f.MoveTo, f.Op)) {
				return nil, errors.New("repeated path in git diff: check for control characters in file names")
			}
		case strings.HasPrefix(line, "--- ") && strings.HasPrefix(p.rest, "+++ "):
			err = p.unified(&f, line[4:], false)
		case strings.HasPrefix(line, "Binary files "):
			names, ok := strings.CutSuffix(line[len("Binary files "):], " differ")
			old, next, pair := strings.Cut(names, " and ")
			if !ok || !pair || strings.Contains(next, " and ") {
				return nil, malformed
			}
			f.Binary = true
			err = labels(&f, name(old), name(next), false)
		case strings.HasPrefix(line, "diff --cc "), strings.HasPrefix(line, "diff --combined "), strings.HasPrefix(line, "@@@"):
			return nil, errors.New("combined diffs are not supported: present a diff against one parent")
		default:
			if len(files) == 0 {
				continue
			}
			return nil, malformed
		}
		if err != nil {
			return nil, err
		}
		if f.Path == "" || strings.ContainsRune(f.Path+f.MoveTo, 0) {
			return nil, malformed
		}
		if len(files) == maxFiles {
			return nil, errors.New("more than 500 files: present the change in parts")
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		return nil, errors.New("no changes found: use a unified diff, git diff or jj diff --git")
	}
	return files, nil
}

// Git quotes some names with C escapes including octal UTF-8 bytes.
// jj can also emit literal tabs. Only discard a timestamp or delimiter.
var timestamp = regexp.MustCompile("\\t(?:[0-9]{4}-[0-9]{2}-[0-9]{2} .*)?$")

func name(s string) string {
	if strings.HasPrefix(s, `"`) {
		v, err := strconv.Unquote(s)
		if err != nil {
			return ""
		}
		s = v
	}
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return ""
	}
	return s
}

func labels(f *transcript.FileDiff, old, next string, git bool) error {
	if old == "" || next == "" || old == "/dev/null" && next == "/dev/null" {
		return malformed
	}
	if git {
		old = strings.TrimPrefix(old, "a/")
		next = strings.TrimPrefix(next, "b/")
	}
	op, path := "modify", next
	if old == "/dev/null" {
		op = "add"
	}
	if next == "/dev/null" {
		op, path = "delete", old
	}
	if f.MoveTo != "" {
		if old != f.Path || next != f.MoveTo {
			return malformed
		}
		return nil
	}
	if git && op == "modify" && old != next || f.Op != "" && f.Op != op {
		return malformed
	}
	f.Op, f.Path = op, path
	return nil
}

func (p *patch) unified(f *transcript.FileDiff, old string, git bool) error {
	next, ok := strings.CutPrefix(p.pop(), "+++ ")
	if !ok {
		return malformed
	}
	clean := func(s string) string { return name(timestamp.ReplaceAllString(s, "")) }
	if err := labels(f, clean(old), clean(next), git); err != nil {
		return err
	}
	if err := p.hunks(f); err != nil {
		return err
	}
	if f.Op == "add" && f.Removed != 0 || f.Op == "delete" && f.Added != 0 {
		return malformed
	}
	return nil
}

// GNU diff repeats its command before each pair in a directory diff.
// The short options may be grouped or separate and in any order.
var diffOptions = regexp.MustCompile(`^diff (?:-[ruN]+ )+`)

func recursiveDiff(line string) bool {
	options := diffOptions.FindString(line)
	return strings.Contains(options, "r") && strings.Contains(options, "u")
}

var mode = regexp.MustCompile("^[0-7]{6}$")

// The two paths in diff --git may contain unquoted spaces. For a
// rename/copy use its explicit pair. For a mode-only change or binary
// file the two paths match, so the separator is exactly in the middle.
func (p *patch) git(f *transcript.FileDiff, pair string) error {
	var binary string
	if !strings.Contains(pair, " ") {
		return malformed
	}
	for p.rest != "" && !strings.HasPrefix(p.rest, "diff --git ") {
		line := p.pop()
		if line == "" {
			continue
		}
		if f.Binary {
			return malformed
		}
		switch {
		case strings.HasPrefix(line, "index "), strings.HasPrefix(line, "similarity index "), strings.HasPrefix(line, "dissimilarity index "):
			continue
		case strings.HasPrefix(line, "--- "):
			if err := p.unified(f, line[4:], true); err != nil {
				return err
			}
			return checkPair(pair, "", f)
		case strings.HasPrefix(line, "rename from "), strings.HasPrefix(line, "copy from "):
			action, from, _ := strings.Cut(line, " from ")
			to, ok := strings.CutPrefix(p.pop(), action+" to ")
			if !ok || f.Op != "" {
				return malformed
			}
			f.Path, f.MoveTo = name(from), name(to)
			if f.Path == "" || f.MoveTo == "" {
				return malformed
			}
			f.Op = "copy"
			if action == "rename" {
				f.Op = "move"
			}
		case strings.HasPrefix(line, "Binary files ") && strings.HasSuffix(line, " differ") && len(line) > len("Binary files  differ"):
			binary = line[len("Binary files ") : len(line)-len(" differ")]
			f.Binary = true
		default:
			kind, bits, ok := strings.Cut(line, " mode ")
			if !ok || !mode.MatchString(bits) || f.OldMode != "" || f.NewMode != "" || f.MoveTo != "" && kind != "old" {
				return malformed
			}
			switch kind {
			case "new file":
				f.Op, f.NewMode = "add", bits
			case "deleted file":
				f.Op, f.OldMode = "delete", bits
			case "old":
				f.OldMode = bits
				f.NewMode, ok = strings.CutPrefix(p.pop(), "new mode ")
				if !ok || !mode.MatchString(f.NewMode) || bits == f.NewMode {
					return malformed
				}
			default:
				return malformed
			}
		}
	}
	if f.MoveTo == "" {
		mid := len(pair) / 2
		if len(pair)%2 == 0 || pair[mid] != ' ' || f.Op == "" && !f.Binary && f.OldMode == "" {
			return malformed
		}
		f.Path = strings.TrimPrefix(name(pair[:mid]), "a/")
		// Without independent file labels a second separator may be
		// part of a name that jj split over several lines.
		if strings.Contains(f.Path, " b/") {
			return errors.New("ambiguous path in git diff header")
		}
		if f.Op == "" {
			f.Op = "modify"
		}
	}
	return checkPair(pair, binary, f)
}

// Cross-check both labels even when later lines give explicit names.
// jj prints embedded newlines literally, which can create false headers.
func checkPair(pair, binary string, f *transcript.FileDiff) error {
	old, next := "a/"+f.Path, "b/"+f.Path
	if f.MoveTo != "" {
		next = "b/" + f.MoveTo
	}
	if err := matchNames(pair, " ", old, next); err != nil || !f.Binary {
		return err
	}
	switch f.Op {
	case "add":
		old = "/dev/null"
	case "delete":
		next = "/dev/null"
	}
	return matchNames(binary, " and ", old, next)
}

func matchNames(pair, sep, old, next string) error {
	if strings.HasPrefix(pair, `"`) {
		quoted, err := strconv.QuotedPrefix(pair)
		if err != nil || name(quoted) != old {
			return malformed
		}
		old = quoted
	}
	right, ok := strings.CutPrefix(pair, old+sep)
	if !ok || name(right) != next {
		return malformed
	}
	return nil
}
