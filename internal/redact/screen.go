// ANSI, segment and wrap handling ported from collie bridge/redact.ts (MIT).
// Copyright (c) 2026 Altan Sarisin. See NOTICE.
package redact

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Segments scans joined visible text so style boundaries cannot split a secret.
// Each segment retains its rune count. Wrapped is for a terminal grid, whose
// longest rows are assumed to continue on the next row; logs must use false.
func Segments(segments []string, wrapped bool) []string {
	joined := strings.Join(segments, "")
	spans := findSpans(joined, wrapped)
	out := append([]string(nil), segments...)
	if len(spans) == 0 {
		return out
	}
	masked := []rune(applySpans(joined, spans))
	at := 0
	for i, s := range segments {
		n := utf8.RuneCountInString(s)
		out[i] = string(masked[at : at+n])
		at += n
	}
	return out
}

func findSpans(s string, wrapped bool) []span {
	if !wrapped {
		return scan(s)
	}
	rows := strings.SplitAfter(s, "\n")
	width := 0
	for _, row := range rows {
		n := utf8.RuneCountInString(strings.TrimSuffix(strings.TrimSuffix(row, "\n"), "\r"))
		if n > width {
			width = n
		}
	}
	if width == 0 {
		return scan(s)
	}
	var joined strings.Builder
	at := make([]int, 0, len(s))
	offset := 0
	any := false
	for _, row := range rows {
		visible := strings.TrimSuffix(strings.TrimSuffix(row, "\n"), "\r")
		end := len(row)
		if strings.HasSuffix(row, "\n") && utf8.RuneCountInString(visible) == width {
			end = len(visible)
			any = true
		}
		joined.WriteString(row[:end])
		for i := 0; i < end; i++ {
			at = append(at, offset+i)
		}
		offset += len(row)
	}
	if !any {
		return scan(s)
	}
	spans := scan(joined.String())
	for i, sp := range spans {
		spans[i] = span{at[sp.start], at[sp.end-1] + 1}
	}
	return spans
}

var escapes = regexp.MustCompile(`\x1b\[[<=>?]*[0-9;:]*[ -/]*[@-~]?|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?|\x1b(?s:.)?`)

// ANSI masks a terminal grid while preserving every escape, including masks in
// hidden OSC payloads. Transcript Rules also recognize escapes but disable wrap
// inference: a real newline in a log is not a terminal's soft wrap.
func ANSI(s string) string { return ansiText(s, true) }

func ansiText(s string, wrapped bool) string {
	if !strings.ContainsRune(s, '\x1b') {
		return applySpans(s, findSpans(s, wrapped))
	}
	var pieces, controls []string
	at := 0
	for _, m := range escapes.FindAllStringIndex(s, -1) {
		pieces = append(pieces, s[at:m[0]])
		control := s[m[0]:m[1]]
		if strings.HasPrefix(control, "\x1b]") {
			control = Text(control)
		}
		controls = append(controls, control)
		at = m[1]
	}
	pieces = append(pieces, s[at:])
	masked := Segments(pieces, wrapped)
	var out strings.Builder
	out.WriteString(masked[0])
	for i, c := range controls {
		out.WriteString(c)
		out.WriteString(masked[i+1])
	}
	return out.String()
}
