package conv

import (
	"encoding/json"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// A row's preview is independent of paging direction and requested page size.
// Keep 40 KiB for its events and referenced agents, leaving room for page metadata.
// Bodies displaced from a preview are always available through a More handle.
func (s Service) pageRow(r *jsonl.Reader, row jsonl.Row, agents map[string]AgentInfo) ([]transcript.Event, error) {
	if s.repeated != nil {
		if again, err := s.repeated(s.context(), r, row); err != nil || again {
			return nil, err
		}
	}
	gen, events := r.Gen, s.shown(row)
	transcript.Trim(events, s.Key, gen)
	size := func() int {
		return replyBytes(struct {
			Events []transcript.Event   `json:"events"`
			Agents map[string]AgentInfo `json:"agents,omitempty"`
		}{events, pageAgents(agents, events)})
	}
	// Links never push out the text they belong to.
	if size() > 40<<10 {
		for _, e := range events {
			if e.Text != nil {
				e.Text.Links = nil
			}
		}
	}
	if shrink(events, transcript.Handles(s.Key, gen), size) {
		return events, nil
	}
	return s.smallRow(row, gen), nil
}

// shrink cuts the previews of one row's events further until size is at most
// 40 KiB, and says whether it got there.
func shrink(events []transcript.Event, named func(transcript.EventID, string) string, size func() int) bool {
	for _, cap := range []int{512, 128, 0} {
		if size() <= 40<<10 {
			return true
		}
		for i := range events {
			e := &events[i]
			handle := func(field string) string { return named(e.ID, field) }
			clip := func(c *transcript.Clip, field string) {
				if c == nil {
					return
				}
				if len(c.Text) > cap {
					if c.More == nil {
						c.More = &transcript.More{Bytes: len(c.Text), Lines: transcript.Lines(c.Text), Handle: handle(field)}
					}
					c.Text = transcript.Head(c.Text, cap)
				}
				if c.More != nil {
					c.More.Tail = ""
				}
			}
			diff := func(d *transcript.Diff) {
				if d == nil {
					return
				}
				for j := range d.Files {
					f := &d.Files[j]
					b, _ := json.Marshal(f)
					lines := 0
					for _, h := range f.Hunks {
						lines += len(h.Lines)
					}
					if lines > 0 {
						if f.More == nil {
							f.More = &transcript.More{Bytes: len(b), Lines: lines, Handle: handle("diff")}
						}
						f.Hunks = nil
					}
				}
			}
			if e.User != nil {
				clip(&e.User.Clip, "text")
			}
			if e.Text != nil {
				clip(&e.Text.Clip, "text")
			}
			if e.Thinking != nil {
				clip(&e.Thinking.Clip, "text")
			}
			if e.Result != nil {
				clip(&e.Result.Clip, "text")
				if e.Result.Approved != nil {
					clip(&e.Result.Approved.Clip, "approved")
				}
				clip(e.Result.Said, "said")
				diff(e.Result.Diff)
			}
			if e.Task != nil {
				clip(&e.Task.Clip, "text")
			}
			if e.Notice != nil {
				field := "text"
				if e.Notice.Code == "summary" {
					field = "summary"
				}
				clip(&e.Notice.Clip, field)
			}
			if e.Call != nil {
				clip(e.Call.Command, "command")
				if e.Call.Proposal != nil {
					clip(&e.Call.Proposal.Clip, "proposal")
				}
				if e.Call.Agent != nil {
					clip(e.Call.Agent.Prompt, "prompt")
				}
				diff(e.Call.Diff)
			}
		}
	}
	return size() <= 40<<10
}

// Arbitrarily many events or huge non-body metadata cannot be represented by
// byte-only row cursors in one frame. Preserve the whole row behind a
// fetchable notice, just as the reader already represents over-limit raw rows.
func (s Service) smallRow(row jsonl.Row, gen string) []transcript.Event {
	h := (transcript.Handle{Pos: transcript.Pos{KeyH: transcript.KeyHash(s.Key), Gen: gen, Off: row.Off}, Field: "row"}).String()
	return []transcript.Event{overflow(row.Off, len(row.Data), h)}
}

// overflow stands for a row or entry that no preview makes small enough.
func overflow(off int64, size int, handle string) transcript.Event {
	return transcript.Event{ID: transcript.EventID{Off: off}, Kind: "notice", Notice: &transcript.Notice{Code: "row-overflow", Clip: transcript.Clip{Text: "Large transcript row", More: &transcript.More{Bytes: size, Lines: 1, Handle: handle}}}}
}
