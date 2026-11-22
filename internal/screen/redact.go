package screen

import (
	"github.com/afq984/noclip/internal/redact"
	"strings"
	"unicode"
)

// maskRows joins terminal-width wraps before matching secrets, then maps every
// masked rune back to its original row and style. Newlines never move columns.
func maskRows(t Text) []string {
	maxWidth := 0
	for _, row := range t {
		w := 0
		for _, r := range row {
			w += Width(r)
		}
		maxWidth = max(maxWidth, w)
	}
	var joined strings.Builder
	type position struct{ row, col int }
	var positions []position
	out := make([][]rune, len(t))
	for i, row := range t {
		out[i] = []rune(row)
		w := 0
		for j, r := range out[i] {
			joined.WriteRune(r)
			positions = append(positions, position{i, j})
			w += Width(r)
		}
		if i+1 < len(t) && w < maxWidth {
			joined.WriteRune('\n')
			positions = append(positions, position{-1, 0})
		}
	}
	masked := []rune(redact.Text(joined.String()))
	for i, p := range positions {
		if i < len(masked) && p.row >= 0 {
			out[p.row][p.col] = masked[i]
		}
	}
	// An already recognized secret reaching the last nonblank cell can continue
	// at an indented next row, even when it is not the widest row in the grid.
	// Propagate through successive first tokens; favor masking an extra token over
	// returning the tail of a key. Preserve both rune count and display columns.
	for i := 0; i+1 < len(out); i++ {
		original := []rune(t[i])
		last := len(original) - 1
		for last >= 0 && unicode.IsSpace(original[last]) {
			last--
		}
		if last < 0 || out[i][last] != '•' || out[i][last] == original[last] {
			continue
		}
		next := []rune(t[i+1])
		start := 0
		for start < len(next) && unicode.IsSpace(next[start]) {
			start++
		}
		for j := start; j < len(next) && !unicode.IsSpace(next[j]); j++ {
			switch Width(next[j]) {
			case 0:
				continue
			case 2:
				out[i+1][j] = '＊'
			default:
				out[i+1][j] = '•'
			}
		}
	}
	result := make([]string, len(t))
	for i, row := range out {
		result[i] = string(row)
	}
	return result
}
