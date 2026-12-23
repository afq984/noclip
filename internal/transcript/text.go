// Portions adapted from Collie (MIT), Copyright (c) 2026 Altan Sarisin. See NOTICE.

package transcript

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var ansi = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b[@-Z\\\\-_]")

var doorbell = regexp.MustCompile(`^\[(noclip|hub)\] \d+ new messages? from .{1,400}\. Read (it|them) with: .+ msg inbox$`)

// Doorbell classifies a complete channel notice, including historical framing.
func Doorbell(text string) *Notice {
	text = strings.TrimSpace(StripANSI(text))
	if !doorbell.MatchString(text) {
		return nil
	}
	return &Notice{Code: "channel", Clip: Clip{Text: text}}
}

func StripANSI(s string) string { return ansi.ReplaceAllString(s, "") }
func Head(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n < 0 {
		n = 0
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
func Chars(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}
func OneLine(s string) string { return Chars(strings.Join(strings.Fields(s), " "), 200) }
func FirstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			return Chars(strings.TrimSpace(line), 200)
		}
	}
	return ""
}

// PlanTitle is a plan's first heading or line.
func PlanTitle(plan string) string { return strings.TrimLeft(FirstLine(plan), "# ") }
func Lines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}
func Flatten(v *Value) string {
	if v == nil {
		return ""
	}
	if s, ok := v.Scalar.(string); ok {
		return s
	}
	var out []string
	for _, b := range v.List() {
		switch b.Get("type").String() {
		case "text", "input_text", "output_text":
			out = append(out, b.Get("text").String())
		}
	}
	return strings.Join(out, "\n")
}
func ImageBlock(v *Value) Image {
	source := v.Get("source")
	media := source.Get("media_type").String()
	if media == "" {
		media = v.Get("media_type").String()
	}
	data := source.Get("data").String()
	if u := v.Get("image_url").String(); strings.HasPrefix(u, "data:") {
		if i := strings.Index(u, ";base64,"); i >= 0 {
			media = u[5:i]
			data = u[i+8:]
		}
	}
	n := len(data) * 3 / 4
	n -= len(data) - len(strings.TrimRight(data, "="))
	if n < 0 {
		n = 0
	}
	return Image{Media: media, Bytes: n}
}
