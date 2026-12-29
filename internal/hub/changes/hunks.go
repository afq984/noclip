// Package changes reads the diffs agents present for review.
package changes

import (
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/transcript"
)

const maxLines = 20_000

var (
	header       = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@(?: .*|)$`)
	malformed    = errors.New("malformed unified diff. Try git diff with its default a/ and b/ prefixes")
	tooManyLines = errors.New("more than 20,000 diff lines: present the change in parts")
)

// rest is consumed one line at a time. Never allocate from a declared count.
type patch struct {
	rest  string
	lines int
}

func (p *patch) pop() string {
	var line string
	line, p.rest, _ = strings.Cut(p.rest, "\n")
	return strings.TrimSuffix(line, "\r")
}

// span returns [start,count]. An empty range starts just after start.
func span(start, count string) ([2]int, bool) {
	n, err := strconv.ParseUint(start, 10, 31)
	if err != nil {
		return [2]int{}, false
	}
	size := uint64(1)
	if count != "" {
		size, err = strconv.ParseUint(count, 10, 31)
	}
	return [2]int{int(n), int(size)}, err == nil && (n > 0 || size == 0) && n+size <= 1<<31
}

// Number of lines preceding a range on its side. An empty range
// names the line before the insertion point.
func preceding(r [2]int) int {
	if r[1] == 0 {
		return r[0]
	}
	return r[0] - 1
}

// Consume both counts before looking for another file header: "--- name"
// and "+++ name" inside a hunk are ordinary removed and added lines.
func (p *patch) hunks(f *transcript.FileDiff) error {
	var oldEnd, newEnd int
	for strings.HasPrefix(p.rest, "@@") {
		m := header.FindStringSubmatch(p.pop())
		if m == nil {
			return malformed
		}
		old, a := span(m[1], m[2])
		next, b := span(m[3], m[4])
		if !a || !b || old[1]+next[1] == 0 || preceding(old) < oldEnd || preceding(next) < newEnd {
			return malformed
		}
		oldEnd, newEnd = preceding(old)+old[1], preceding(next)+next[1]
		h := transcript.Hunk{Old: old, New: next}
		left, right := old[1], next[1]
		for left != 0 || right != 0 {
			line := p.pop()
			if line == "" {
				return malformed
			}
			p.lines++
			if p.lines > maxLines {
				return tooManyLines
			}
			switch line[0] {
			case '-':
				f.Removed++
			case '+':
				f.Added++
			case ' ':
			default:
				return malformed
			}
			before, after := line[0] != '+', line[0] != '-'
			if before {
				left--
			}
			if after {
				right--
			}
			if left < 0 || right < 0 || before && f.OldNoNewline || after && f.NewNoNewline {
				return malformed
			}
			h.Lines = append(h.Lines, strings.ToValidUTF8(line, "�"))
			if strings.HasPrefix(p.rest, "\\") {
				if p.pop() != `\ No newline at end of file` {
					return malformed
				}
				if before {
					f.OldNoNewline = true
				}
				if after {
					f.NewNoNewline = true
				}
			}
		}
		f.Hunks = append(f.Hunks, h)
	}
	if f.Added+f.Removed == 0 {
		return errors.New("no changed lines in the diff")
	}
	return nil
}
