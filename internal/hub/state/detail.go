package state

import (
	"encoding/json"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/agentwire"
)

type AskDetail struct {
	Dialog    string               `json:"dialog"`
	InputSHA  string               `json:"inputSha"`
	Input     json.RawMessage      `json:"input"`
	Questions []agentwire.Question `json:"questions,omitempty"`
	Truncated *askTruncation       `json:"truncated,omitempty"`
}

type askTruncation struct {
	Bytes      int `json:"bytes"`
	ShownBytes int `json:"shownBytes"`
	Lines      int `json:"lines"`
}

// DetailOf fits a box agent’s question into one 64 KiB frame.
func DetailOf(id string, parts []agentwire.Question) AskDetail {
	d := AskDetail{Dialog: id, Input: json.RawMessage(`{}`), Questions: displayQuestions(parts)}
	b, _ := json.Marshal(d)
	if len(b) > (64<<10)-256 {
		d.Truncated = &askTruncation{Bytes: len(b)}
		for limit := 48 << 10; limit > 0; limit /= 2 {
			d.Questions = clipQuestions(parts, limit)
			d.Truncated.ShownBytes = detailSize(d)
			if b, _ = json.Marshal(d); len(b) <= (64<<10)-256 {
				break
			}
		}
		if len(b) > (64<<10)-256 {
			d.Questions = nil
			d.Truncated.ShownBytes = detailSize(d)
		}
	}
	return d
}

func detailSize(d AskDetail) int {
	d.Truncated = nil
	b, _ := json.Marshal(d)
	return len(b)
}

func cutText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func clipQuestions(full []agentwire.Question, budget int) []agentwire.Question {
	questions := displayQuestions(full)
	for j := range questions {
		q := &questions[j]
		q.Header, q.Question = cutText(q.Header, budget), cutText(q.Question, budget)
		for i := range q.Options {
			o := &q.Options[i]
			o.Label = cutText(o.Label, budget)
			o.Description = cutText(o.Description, min(budget, 800))
			o.Preview = cutText(o.Preview, min(budget, 8<<10))
		}
	}
	return questions
}
func displayQuestions(full []agentwire.Question) []agentwire.Question {
	questions := append([]agentwire.Question(nil), full...)
	for i := range questions {
		q := &questions[i]
		q.Header, q.Question = agentwire.AskDisplay(q.Header), agentwire.AskDisplay(q.Question)
		q.Options = append([]agentwire.QuestionOption{}, q.Options...)
		for j := range q.Options {
			o := &q.Options[j]
			o.Label = agentwire.AskDisplay(o.Label)
			o.Description = agentwire.AskDisplay(o.Description)
			o.Preview = agentwire.AskDisplay(o.Preview)
		}
	}
	return questions
}
