package conv

import (
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/transcript"
	"unicode/utf8"
)

type FetchReply struct {
	Text   string           `json:"text,omitempty"`
	Offset int              `json:"offset"`
	Total  int              `json:"total"`
	Diff   *transcript.Diff `json:"diff,omitempty"`
}

func (s Service) Fetch(handle string, offset, limit int, envelopes ...int) (FetchReply, error) {
	envelope := 1024
	if len(envelopes) > 0 && envelopes[0] > 0 {
		envelope = envelopes[0]
	}
	budget := (20 << 10) - envelope
	h, e := transcript.ParseHandle(handle)
	if e != nil {
		return FetchReply{}, e
	}
	r, e := s.open()
	if e != nil {
		return FetchReply{}, e
	}
	defer r.Close()
	if h.KeyH != transcript.KeyHash(s.Key) || h.Gen != r.Gen {
		return FetchReply{}, fmt.Errorf("foreign or rewritten handle")
	}
	row, ok, e := r.Next(h.Off)
	if e != nil {
		return FetchReply{}, e
	}
	if !ok || row.Off != h.Off {
		return FetchReply{}, fmt.Errorf("missing row")
	}
	if h.Field == "row" {
		v, err := transcript.Decode(row.Data)
		if err != nil {
			return FetchReply{}, err
		}
		data, err := json.Marshal(v)
		if err != nil {
			return FetchReply{}, err
		}
		return fetchText(string(data), offset, limit, budget)
	}
	defer s.startPage()()
	events := s.shown(row)
	if h.N >= len(events) {
		return FetchReply{}, fmt.Errorf("missing event")
	}
	text, diff, ok := transcript.Field(events[h.N], h.Field)
	if !ok {
		return FetchReply{}, fmt.Errorf("missing field")
	}
	return fetchField(text, diff, offset, limit, budget)
}

func fetchField(text string, diff *transcript.Diff, offset, limit, budget int) (FetchReply, error) {
	if diff != nil {
		reply := FetchReply{Diff: diff}
		if replyBytes(reply) <= budget {
			return reply, nil
		}
		// Large structured diffs use the existing paginated text response.
		data, err := json.Marshal(diff)
		if err != nil {
			return FetchReply{}, err
		}
		return fetchText(string(data), offset, limit, budget)
	}
	return fetchText(text, offset, limit, budget)
}

func fetchText(text string, offset, limit, budget int) (FetchReply, error) {
	if offset < 0 || offset > len(text) {
		return FetchReply{}, fmt.Errorf("invalid offset")
	}
	for offset < len(text) && !utf8.RuneStart(text[offset]) {
		offset++
	}
	if limit <= 0 || limit > 20<<10 {
		limit = 20 << 10
	}
	part := transcript.Head(text[offset:], limit)
	if part == "" && offset < len(text) {
		return FetchReply{}, fmt.Errorf("limit cannot hold next UTF-8 rune")
	}
	// JSON escaping can expand one byte to six. Measure the complete response.
	out := FetchReply{Text: part, Offset: offset, Total: len(text)}
	for replyBytes(out) > budget {
		n := len(out.Text) / 2
		out.Text = transcript.Head(out.Text, n)
		if out.Text == "" && offset < len(text) {
			return FetchReply{}, fmt.Errorf("envelope cannot hold next UTF-8 rune")
		}
	}
	return out, nil
}

func (f FetchReply) MarshalJSON() ([]byte, error) {
	if f.Diff != nil {
		return json.Marshal(struct {
			Diff *transcript.Diff `json:"diff"`
		}{f.Diff})
	}
	return json.Marshal(struct {
		Text   string `json:"text"`
		Offset int    `json:"offset"`
		Total  int    `json:"total"`
	}{f.Text, f.Offset, f.Total})
}
