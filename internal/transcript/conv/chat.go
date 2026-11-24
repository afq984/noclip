package conv

import (
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"strings"
)

func (s Service) filteredRow(row jsonl.Row, gen string, agents map[string]AgentInfo, filter string) []transcript.Event {
	if filter != "chat" {
		return s.pageRow(row, gen, agents)
	}
	var out []transcript.Event
	for _, ev := range s.row(row) {
		event := transcript.Event{ID: ev.ID, Kind: ev.Kind, TS: ev.TS, ChannelOnly: true}
		switch {
		case ev.Boundary != nil:
			event.Boundary = ev.Boundary
		case ev.Call != nil && ev.Call.Channel != nil:
			call := ev.Call
			event.Call = &transcript.ToolCall{CallID: call.CallID, Name: call.Name, Channel: call.Channel}
		case ev.Result != nil && ev.Result.Channel != nil:
			result := ev.Result
			var owner []transcript.ChannelMessage
			for _, m := range result.Channel.Msgs {
				if m.Owner {
					owner = append(owner, m)
				}
			}
			if len(owner) == 0 {
				continue
			}
			event.Result = &transcript.ToolResult{CallID: result.CallID, Status: result.Status, Channel: &transcript.ChannelResult{Msgs: owner}}
		default:
			continue
		}
		out = append(out, event)
	}
	return out
}

func countSlots(events []transcript.Event) int {
	var n int
	for _, e := range events {
		if e.Result != nil && e.Result.Channel != nil {
			n += len(e.Result.Channel.Msgs)
		}
	}
	return n
}

// Filtered calls and results can cross a page boundary. Wait for a pair
// before shortening the tail read so the first page can render chat.
func hasOwnerSlot(events []transcript.Event) bool {
	calls := map[string]bool{}
	for _, e := range events {
		if e.Call != nil && e.Call.Channel != nil {
			calls[e.Call.CallID] = true
		}
		if e.Result != nil && e.Result.Channel != nil && calls[e.Result.CallID] {
			return true
		}
	}
	return false
}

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
