package filelink

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
)

const maxLine = 2000

// Occurrence identifies a link in source order. Offsets count Unicode code points.
type Occurrence struct {
	Start, End int
	Label      string
	Target     string
}

type sourceLine struct {
	text  []rune
	start int
	skip  bool
}

// Find reads the explicit Markdown link forms in agent conversations. Definitions and code
// are never link uses. Work at each delimiter has a fixed bound.
func Find(source string) []Occurrence {
	full := []rune(source)
	paragraphs, defs := split(source)
	var found []Occurrence
	for _, p := range paragraphs {
		scanLinks(full[p.start:p.end], p.start, defs, &found)
	}
	return found
}

// Code is what stands in the code spans of a text, in order, outside its code
// blocks: what a path in code marks is taken from.
func Code(source string) []string {
	full := []rune(source)
	paragraphs, _ := split(source)
	var found []string
	for _, p := range paragraphs {
		text := full[p.start:p.end]
		ends := codeEnds(text)
		for i := 0; i < len(text); {
			switch {
			case text[i] == '\\' && i+1 < len(text) && punctuation(text[i+1]):
				i += 2
			case text[i] == '`':
				width := 1
				for i+width < len(text) && text[i+width] == '`' {
					width++
				}
				if end, ok := ends[i]; ok {
					found = append(found, string(text[i+width:end-width]))
					i = end
				} else {
					i += width
				}
			default:
				i++
			}
		}
	}
	return found
}

type paragraph struct{ start, end int }

// split gives the runs of lines in which links and code spans are read, and the
// definitions of the reference links.
func split(source string) (paragraphs []paragraph, defs map[string]string) {
	var lines []sourceLine
	start := 0
	for _, line := range strings.Split(source, "\n") {
		runes := []rune(line)
		lines = append(lines, sourceLine{runes, start, false})
		start += len(runes) + 1
	}
	defs = make(map[string]string)
	var fence rune
	fenceWidth := 0
	for i := range lines {
		line := &lines[i]
		mark, width, rest := fenceMarker(line.text)
		if fence != 0 {
			line.skip = true
			if mark == fence && width >= fenceWidth && strings.TrimFunc(rest, space) == "" {
				fence = 0
			}
			continue
		}
		if mark != 0 {
			fence, fenceWidth = mark, width
			line.skip = true
			continue
		}
		line.skip = units(line.text) > maxLine || strings.TrimFunc(string(line.text), space) == ""
		if !line.skip {
			if key, target := definition(line.text); key != "" {
				line.skip = true
				if _, exists := defs[key]; !exists && len(defs) < 1000 {
					defs[key] = target
				}
			}
		}
	}

	for i := 0; i < len(lines); {
		if lines[i].skip {
			i++
			continue
		}
		start := lines[i].start
		for i < len(lines) && !lines[i].skip {
			i++
		}
		last := lines[i-1]
		paragraphs = append(paragraphs, paragraph{start, last.start + len(last.text)})
	}
	return paragraphs, defs
}

func units(s []rune) int {
	n := len(s)
	for _, r := range s {
		if utf16.RuneLen(r) == 2 {
			n++
		}
	}
	return n
}

func fenceMarker(line []rune) (rune, int, string) {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if i == len(line) || line[i] != '`' && line[i] != '~' {
		return 0, 0, ""
	}
	start, mark := i, line[i]
	for i < len(line) && line[i] == mark {
		i++
	}
	if i-start < 3 || mark == '`' && slices.Contains(line[i:], '`') {
		return 0, 0, ""
	}
	return mark, i - start, string(line[i:])
}

func refKey(label string) string {
	return strings.ToLower(strings.Join(strings.FieldsFunc(label, space), " "))
}

func definition(line []rune) (string, string) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i+2 >= len(line) || line[i] != '[' || line[i+1] == '^' {
		return "", ""
	}
	end := labelEnd(line, i, 200)
	if end < 0 || end+2 >= len(line) || line[end+1] != ':' || !space(line[end+2]) {
		return "", ""
	}
	target, next := destination(line, skipSpace(line, end+2), false)
	if next < 0 {
		return "", ""
	}
	if finish(line, next, 0) != len(line) {
		return "", ""
	}
	return refKey(unquote(line[i+1 : end])), target
}

func scanLinks(text []rune, base int, defs map[string]string, found *[]Occurrence) {
	// Find the next equal-length backtick run in constant time, even in a
	// paragraph of unmatched delimiters.
	code := codeEnds(text)
	for i := 0; i < len(text); {
		start := i
		switch text[i] {
		case '\\':
			if i+1 < len(text) && punctuation(text[i+1]) {
				i += 2
				continue
			}
		case '`':
			end, ok := code[i]
			if ok {
				i = end
				continue
			}
			for i < len(text) && text[i] == '`' {
				i++
			}
			continue
		case '<':
			j := i + 1
			for j < len(text) && j-i <= 501 && text[j] != '>' && text[j] != '<' && !space(text[j]) {
				j++
			}
			if j < len(text) && text[j] == '>' {
				target := string(text[i+1 : j])
				if len(target) >= 7 && strings.EqualFold(target[:7], "file://") {
					*found = append(*found, Occurrence{base + i, base + j + 1, target, target})
					i = j + 1
					continue
				}
			}
		case '!':
			if i+1 >= len(text) || text[i+1] != '[' {
				break
			}
			i++
			fallthrough
		case '[':
			end := labelEnd(text, i, 500)
			if end < 0 {
				break
			}
			label := text[i+1 : end]
			target, next := useTarget(text, end+1, label, defs)
			if next < 0 {
				break
			}
			if IsFile(target) {
				*found = append(*found, Occurrence{base + start, base + next, string(label), target})
			}
			// An image may sit in the label of a link, as in a linked badge.
			if i == start && slices.Contains(label, '[') {
				scanLinks(label, base+i+1, defs, found)
			}
			i = next
			continue
		}
		i = start + 1
	}
}

func codeEnds(text []rune) map[int]int {
	result, byWidth := make(map[int]int), make(map[int]int)
	for i := len(text) - 1; i >= 0; {
		if text[i] != '`' {
			i--
			continue
		}
		end := i + 1
		for i >= 0 && text[i] == '`' {
			i--
		}
		width := end - i - 1
		if closeEnd, exists := byWidth[width]; exists {
			result[i+1] = closeEnd
		}
		byWidth[width] = end
	}
	return result
}

func labelEnd(text []rune, start, limit int) int {
	depth := 0
	for i := start + 1; i < len(text) && i-start <= limit+1; i++ {
		switch text[i] {
		case '\\':
			if i+1 < len(text) && punctuation(text[i+1]) {
				i++
			}
		case '[':
			// The existing renderer supports images inside link labels.
			if text[i-1] != '!' || depth != 0 {
				return -1
			}
			depth++
		case ']':
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return -1
}

func useTarget(text []rune, next int, label []rune, defs map[string]string) (string, int) {
	if next < len(text) {
		switch text[next] {
		case '(':
			target, end := destination(text, skipSpace(text, next+1), true)
			if end >= 0 {
				if end = finish(text, end, ')'); end >= 0 {
					return target, end
				}
			}
			return "", -1
		case '[':
			if end := labelEnd(text, next, 200); end >= 0 {
				key := refKey(unquote(text[next+1 : end]))
				if key == "" {
					key = refKey(unquote(label))
				}
				if target, ok := defs[key]; ok {
					return target, end + 1
				}
			}
			return "", -1
		}
	}
	if len(label) <= 200 {
		if target, ok := defs[refKey(unquote(label))]; ok {
			return target, next
		}
	}
	return "", -1
}

func destination(text []rune, start int, inline bool) (string, int) {
	if start >= len(text) {
		return "", -1
	}
	if text[start] == '<' {
		for i := start + 1; i < len(text) && i-start <= 501; i++ {
			switch text[i] {
			case '<', '\n':
				return "", -1
			case '>':
				return unquote(text[start+1 : i]), i + 1
			}
		}
		return "", -1
	}
	depth := 0
	i := start
	for ; i < len(text) && i-start <= 500 && !space(text[i]); i++ {
		switch text[i] {
		case '\\':
			if i+1 < len(text) && punctuation(text[i+1]) {
				i++
			}
		case '(':
			if depth != 0 {
				return "", -1
			}
			depth++
		case ')':
			if depth == 0 && inline {
				return unquote(text[start:i]), i
			}
			if depth == 0 {
				return "", -1
			}
			depth--
		}
	}
	if depth == 0 && i > start && i-start <= 500 {
		return unquote(text[start:i]), i
	}
	return "", -1
}

func finish(text []rune, next int, closer rune) int {
	i := skipSpace(text, next)
	if i > next && i < len(text) {
		end := text[i]
		if end == '(' {
			end = ')'
		}
		if end == '\'' || end == '"' || end == ')' && text[i] == '(' {
			i++
			start := i
			for i < len(text) && i-start <= 300 && text[i] != end && text[i] != '\n' {
				i++
			}
			if i == len(text) || text[i] != end {
				return -1
			}
			i = skipSpace(text, i+1)
		}
	}
	if closer == 0 && i == len(text) {
		return i
	}
	if i < len(text) && text[i] == closer {
		return i + 1
	}
	return -1
}

func space(r rune) bool { return r == '\ufeff' || unicode.IsSpace(r) && r != '\u0085' }

func skipSpace(text []rune, from int) int {
	i := from
	for i < len(text) && i-from < 20 && space(text[i]) {
		i++
	}
	return i
}

func punctuation(r rune) bool {
	return r >= '!' && r <= '/' || r >= ':' && r <= '@' || r >= '[' && r <= '`' || r >= '{' && r <= '~'
}

func unquote(text []rune) string {
	if !slices.Contains(text, '\\') {
		return string(text)
	}
	var out strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' && i+1 < len(text) && punctuation(text[i+1]) {
			i++
		}
		out.WriteRune(text[i])
	}
	return out.String()
}
