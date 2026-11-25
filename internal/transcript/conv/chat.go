package conv

import (
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"strings"
)

func (s Service) LastText(body string) (string, error) {
	r, err := s.open()
	if err != nil {
		return "", err
	}
	defer r.Close()
	for pos := r.End; pos > 0 && r.End-pos < jsonl.RawBudget; {
		row, ok, err := r.Prev(pos)
		if err != nil || !ok {
			return "", err
		}
		events := s.row(row)
		for i := len(events) - 1; i >= 0; i-- {
			ev := events[i]
			switch {
			case ev.Text != nil:
				if strings.TrimSpace(ev.Text.Text) == strings.TrimSpace(body) {
					return ev.ID.String(), nil
				}
				return "", nil
			case ev.User != nil && ev.User.Source == "prompt", ev.Call != nil:
				return "", nil
			}
		}
		pos = row.Off
	}
	return "", nil
}
