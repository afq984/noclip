package agentwire

import (
	"fmt"
	"strings"
)

type Question struct {
	Header      string           `json:"header,omitempty"`
	Question    string           `json:"question"`
	MultiSelect bool             `json:"multiSelect"`
	Options     []QuestionOption `json:"options"`
}

type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Preview     string `json:"preview,omitempty"`
}

type Answer struct {
	Q     int    `json:"q"`
	Picks []int  `json:"picks"`
	Text  string `json:"text,omitempty"`
}

// AskDisplay makes control characters in questions and answers visible.
func AskDisplay(text string) string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	var display strings.Builder
	for _, char := range text {
		switch {
		case char < ' ' && char != '\n' && char != '\t':
			display.WriteRune(0x2400 + char)
		case char == 0x7f:
			display.WriteRune('␡')
		case char >= 0x80 && char <= 0x9f, char >= 0x202a && char <= 0x202e,
			char >= 0x2066 && char <= 0x2069, char == 0x200e, char == 0x200f, char == 0x061c:
			fmt.Fprintf(&display, "\\u%04x", char)
		default:
			display.WriteRune(char)
		}
	}
	return display.String()
}

// FilenameDisplay uses the same visible escapes as AskDisplay and keeps names
// on one line for download attributes, headers, and the attachment cache.
func FilenameDisplay(name string) string {
	return strings.NewReplacer("\n", "␊", "\t", "␉").Replace(AskDisplay(name))
}

// QuestionAnswers validates the complete answer and maps picks to the supplied labels.
func QuestionAnswers(questions []Question, answers []Answer) (map[string]string, bool) {
	if len(questions) == 0 || len(answers) != len(questions) {
		return nil, false
	}
	values := make(map[string]string, len(questions))
	seen := make(map[int]bool, len(questions))
	for _, answer := range answers {
		if answer.Q < 0 || answer.Q >= len(questions) || seen[answer.Q] {
			return nil, false
		}
		seen[answer.Q] = true
		q := questions[answer.Q]
		count := len(answer.Picks)
		if answer.Text != "" {
			count++
		}
		if count == 0 || !q.MultiSelect && count > 1 {
			return nil, false
		}
		labels := make([]string, 0, count)
		picks := make(map[int]bool, len(answer.Picks))
		for _, pick := range answer.Picks {
			if pick < 0 || pick >= len(q.Options) || picks[pick] {
				return nil, false
			}
			picks[pick] = true
			labels = append(labels, q.Options[pick].Label)
		}
		if answer.Text != "" {
			labels = append(labels, answer.Text)
		}
		values[q.Question] = strings.Join(labels, ", ")
	}
	return values, len(values) == len(questions)
}
