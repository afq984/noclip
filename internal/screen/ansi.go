// Package screen converts one live ANSI read into runs, hashes and profile input.
package screen

import (
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Text []string
type cell struct {
	r     rune
	style coordapi.Style
}
type Grid [][]cell

// Parse drops every escape except SGR. Pane reads are snapshots, not PTY output:
// cursor moves must never be interpreted as commands against the returned grid.
func Parse(s string) Grid {
	g := Grid{[]cell{}}
	style := coordapi.Style{}
	for i := 0; i < len(s); {
		if s[i] == 27 {
			i++
			if i == len(s) {
				break
			}
			c := s[i]
			i++
			switch c {
			case '[':
				start := i
				for i < len(s) && !(s[i] >= 0x40 && s[i] <= 0x7e) {
					i++
				}
				if i < len(s) {
					if s[i] == 'm' {
						sgr(&style, s[start:i])
					}
					i++
				}
			case ']', 'P', '^', '_':
				for i < len(s) {
					if s[i] == 7 && c == ']' {
						i++
						break
					}
					if s[i] == 27 && i+1 < len(s) && s[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			default:
				if c >= 0x20 && c <= 0x2f {
					for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
						i++
					}
					if i < len(s) {
						i++
					}
				}
			}
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		if r == 0x9b {
			start := i
			for i < len(s) && !(s[i] >= 0x40 && s[i] <= 0x7e) {
				i++
			}
			if i < len(s) {
				if s[i] == 'm' {
					sgr(&style, s[start:i])
				}
				i++
			}
			continue
		}
		if r == 0x9d || r == 0x90 || r == 0x9e || r == 0x9f {
			for i < len(s) {
				if s[i] == 7 && r == 0x9d {
					i++
					break
				}
				if s[i] == 27 && i+1 < len(s) && s[i+1] == '\\' {
					i += 2
					break
				}
				if strings.HasPrefix(s[i:], "\u009c") {
					i += 2
					break
				}
				_, n := utf8.DecodeRuneInString(s[i:])
				i += n
			}
			continue
		}
		if r == '\n' {
			g = append(g, []cell{})
			continue
		}
		if r == '\r' || r < 32 && r != '\t' || r >= 0x7f && r <= 0x9f {
			continue
		}
		if r == '\t' {
			col := 0
			for _, c := range g[len(g)-1] {
				col += Width(c.r)
			}
			for n := 8 - col%8; n > 0; n-- {
				g[len(g)-1] = append(g[len(g)-1], cell{' ', style})
			}
			continue
		}
		g[len(g)-1] = append(g[len(g)-1], cell{r, style})
	}
	// Herdr represents line breaks and unused right cells inconsistently. Canonicalize
	// only trailing blanks, keeping leading columns and every nonblank cell's style.
	for i := range g {
		for len(g[i]) > 0 && g[i][len(g[i])-1].r == ' ' && g[i][len(g[i])-1].style == (coordapi.Style{}) {
			g[i] = g[i][:len(g[i])-1]
		}
	}
	if len(g) > 1 && len(g[len(g)-1]) == 0 {
		g = g[:len(g)-1]
	}
	return g
}
func (g Grid) Text() Text { return g.text(true, -1) }

// NonDimText omits dim cells, including generated composer suggestions.
func (g Grid) NonDimText() Text { return g.text(false, -1) }

// InputText reads a composer region sliced immediately after its prompt glyph.
// The undimmed reverse cell immediately after the following space is a drawn
// suggestion cursor only when the next cell is dim and non-space. Keep the
// original grid intact for paste detection, frame rendering and hashes.
func (g Grid) InputText() Text {
	cursor := -1
	if len(g) > 0 && len(g[0]) >= 3 {
		row := g[0]
		if unicode.IsSpace(row[0].r) && row[1].style.Reverse && !row[1].style.Dim && row[2].style.Dim && !unicode.IsSpace(row[2].r) {
			cursor = 1
		}
	}
	return g.text(false, cursor)
}

func (g Grid) text(includeDim bool, cursor int) Text {
	out := make(Text, len(g))
	for i, row := range g {
		var b strings.Builder
		for j, c := range row {
			if (includeDim || !c.style.Dim) && !(i == 0 && j == cursor) {
				b.WriteRune(c.r)
			}
		}
		out[i] = strings.TrimRight(b.String(), " ")
	}
	return out
}
func sgr(s *coordapi.Style, raw string) {
	var fields []string
	for _, field := range strings.Split(raw, ";") {
		parts := strings.Split(field, ":")
		if len(parts) > 1 {
			if parts[0] == "38" || parts[0] == "48" {
				if len(parts) == 6 && parts[1] == "2" {
					parts = append(parts[:2], parts[3:]...)
				}
				fields = append(fields, parts...)
			} else {
				fields = append(fields, parts[0])
			}
		} else {
			fields = append(fields, field)
		}
	}
	nums := make([]int, len(fields))
	for i, v := range fields {
		if v != "" {
			n, e := strconv.Atoi(v)
			if e != nil {
				return
			}
			nums[i] = n
		}
	}
	for i := 0; i < len(nums); i++ {
		n := nums[i]
		switch {
		case n == 0:
			*s = coordapi.Style{}
		case n == 1:
			s.Bold = true
		case n == 2:
			s.Dim = true
		case n == 3:
			s.Italic = true
		case n == 4 || n == 21:
			s.Underline = true
		case n == 7:
			s.Reverse = true
		case n == 9:
			s.Strike = true
		case n == 22:
			s.Bold = false
			s.Dim = false
		case n == 23:
			s.Italic = false
		case n == 24:
			s.Underline = false
		case n == 27:
			s.Reverse = false
		case n == 29:
			s.Strike = false
		case n == 39:
			s.FG = ""
		case n == 49:
			s.BG = ""
		case n >= 30 && n <= 37:
			s.FG = fmt.Sprint(n - 30)
		case n >= 40 && n <= 47:
			s.BG = fmt.Sprint(n - 40)
		case n >= 90 && n <= 97:
			s.FG = fmt.Sprint(n - 90 + 8)
		case n >= 100 && n <= 107:
			s.BG = fmt.Sprint(n - 100 + 8)
		case n == 38 || n == 48:
			color := ""
			if i+2 < len(nums) && nums[i+1] == 5 {
				if nums[i+2] >= 0 && nums[i+2] <= 255 {
					color = fmt.Sprint(nums[i+2])
				}
				i += 2
			} else if i+4 < len(nums) && nums[i+1] == 2 {
				r, g, b := nums[i+2], nums[i+3], nums[i+4]
				if r >= 0 && r <= 255 && g >= 0 && g <= 255 && b >= 0 && b <= 255 {
					color = fmt.Sprintf("#%02x%02x%02x", r, g, b)
				}
				i += 4
			}
			if n == 38 {
				s.FG = color
			} else {
				s.BG = color
			}
		}
	}
}

// CodexPrompt identifies the latest complete submitted prompt painted by the
// TUI. Codex renders submitted prompts as a dim, bold pointer on a filled
// background. The editable composer and numbered menus use different styles.
func (g Grid) CodexPrompt() string {
	start := 0
	rows := g.Text()
	for i, row := range rows {
		if strings.Contains(row, ">_ OpenAI Codex (v") {
			start = i + 1
		}
	}
	for i := len(g) - 1; i >= start; i-- {
		row := g[i]
		if len(row) < 3 || row[0].r != '›' || row[1].r != ' ' {
			continue
		}
		marker := row[0].style
		if !marker.Dim || !marker.Bold || marker.BG == "" || row[2].style.BG != marker.BG {
			continue
		}
		prompt := []string{strings.TrimPrefix(rows[i], "› ")}
		for j := i + 1; j < len(g) && len(g[j]) > 0 && g[j][0].style.BG == marker.BG; j++ {
			prompt = append(prompt, rows[j])
		}
		return strings.Join(strings.Fields(strings.Join(prompt, " ")), " ")
	}
	return ""
}
