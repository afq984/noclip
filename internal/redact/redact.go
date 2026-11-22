// Package redact masks high-confidence secret shapes in outgoing text.
// Ported from collie bridge/redact.ts, commit 9eeedd89b380ac19005da6aa0f72f09a1df2df9c.
// Copyright (c) 2026 Altan Sarisin. MIT License; see NOTICE.
package redact

import (
	"regexp"
	"strings"
)

const Mask = "•"

// Version changes whenever masking behavior changes, invalidating transcript caches.
const Version = "collie1-go2"

type Rules struct{}

func (Rules) Version() string        { return Version }
func (Rules) Redact(s string) string { return ansiText(s, false) }

type family struct {
	re          *regexp.Regexp
	keep, group int
	named       bool
}

var families = []family{
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`), 4, 0, false},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}`), 4, 0, false},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}`), 4, 0, false},
	{regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`), 4, 0, false},
	{regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), 4, 0, false},
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35,}`), 4, 0, false},
	{regexp.MustCompile(`\bglpat-[0-9A-Za-z_-]{20,}`), 4, 0, false},
	{regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36,}`), 4, 0, false},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), 4, 0, false},
	{regexp.MustCompile(`\b[Bb]earer[ \t]+([A-Za-z0-9._~+/=-]{20,})`), 0, 1, false},
	{regexp.MustCompile(`(?i)(?:pass(?:word|wd|phrase)|secret|token|api[_-]?key|access[_-]?key)(?:[_-]?key)?["']?[ \t]{0,3}[:=][ \t]{0,3}["']?([\x21\x23-\x25\x28-\x2b\x2d-\x3a\x3d\x3f-\x5f\x61-\x7e]{8,})`), 0, 1, true},
}
var notValue = regexp.MustCompile(`^(?:[$%{(<\[]|(?:undefined|required|optional|boolean)$|[A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)+[()\[\]{}]*$|[A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)*(?:\([^()]*\)|\[[^\[\]]*\])[)\]}]*$)`)
var prefixed = regexp.MustCompile(`^(?:sk-|gh[pousr]_|github_pat_|xox[abprs]-|AKIA|AIza|glpat-|npm_|eyJ)`)
var pemBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
var pemEnd = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY-----`)
var pemBodyLine = regexp.MustCompile(`^[A-Za-z0-9+/=:,\- \t]*$`)

// JavaScript's \s includes Unicode whitespace; Go's regexp \s is ASCII only.
var pemBody = regexp.MustCompile(`^[A-Za-z0-9+/=:,\\\-\s\x{000b}\x{00a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]*$`)

const pemMaxBody = 16384

type span struct{ start, end int }

// Text preserves runes and line breaks outside secret spans. A mask replaces each
// secret character, so rune counts remain stable; UTF-8 byte counts can increase.
// Plain text is not a terminal grid: newlines are never guessed to be soft wraps.
func Text(s string) string { return applySpans(s, scan(s)) }

func scan(s string) []span {
	var spans []span
	for _, f := range families {
		for _, m := range f.re.FindAllStringSubmatchIndex(s, -1) {
			start, end := m[2*f.group], m[2*f.group+1]
			keep := f.keep
			if f.named {
				value := s[start:end]
				if notValue.MatchString(value) {
					continue
				}
				if prefixed.MatchString(value) {
					keep = 4
				}
			}
			if start+keep < end {
				spans = append(spans, span{start + keep, end})
			}
		}
	}
	return pemSpans(s, spans)
}

func applySpans(s string, spans []span) string {
	if len(spans) == 0 {
		return s
	}
	masked := make([]bool, len(s))
	for _, sp := range spans {
		for i := sp.start; i < sp.end; i++ {
			masked[i] = true
		}
	}
	var out strings.Builder
	out.Grow(len(s))
	for i, r := range s {
		if masked[i] && r != '\n' && r != '\r' {
			out.WriteString(Mask)
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func pemSpans(s string, spans []span) []span {
	// Precompute marker positions once: repeated BEGIN lines must not rescan the
	// remaining input looking for the same END (quadratic in the upstream bug).
	ends := pemEnd.FindAllStringIndex(s, -1)
	next, skip := 0, 0
	for _, m := range pemBegin.FindAllStringIndex(s, -1) {
		if m[0] < skip {
			continue
		}
		start := m[1]
		for next < len(ends) && ends[next][0] < start {
			next++
		}
		if next < len(ends) {
			end := ends[next]
			if end[0]-start <= pemMaxBody && pemBody.MatchString(s[start:end[0]]) {
				spans = append(spans, span{start, end[0]})
				skip = end[1]
				continue
			}
		}
		cursor := strings.IndexByte(s[start:], '\n')
		if cursor < 0 {
			continue
		}
		cursor += start
		last := start
		for cursor >= 0 && cursor-start <= pemMaxBody {
			lineStart := cursor + 1
			end := strings.IndexByte(s[lineStart:], '\n')
			if end < 0 {
				end = len(s)
			} else {
				end += lineStart
			}
			line := s[lineStart:end]
			if strings.TrimSpace(line) == "" || strings.Contains(line, "-----") || !pemBodyLine.MatchString(line) {
				break
			}
			last = end
			if end == len(s) {
				break
			}
			cursor = end
		}
		if last > start {
			spans = append(spans, span{start, last})
		}
	}
	return spans
}
