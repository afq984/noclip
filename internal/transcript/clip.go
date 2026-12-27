package transcript

import (
	"encoding/json"
	"slices"
	"strings"
)

func more(s, h string) *More { return &More{Bytes: len(s), Lines: Lines(s), Handle: h} }
func clipBytes(c *Clip, threshold, head int, h string) {
	if len(c.Text) > threshold {
		s := c.Text
		c.Text = Head(s, head)
		c.More = more(s, h)
	}
}
func clipChars(c *Clip, n int, h string) {
	s := c.Text
	c.Text = Chars(s, n)
	if c.Text != s {
		c.More = more(s, h)
	}
}
func lineHead(s string, n, bytes int) string {
	parts := strings.Split(s, "\n")
	if len(parts) > n {
		parts = parts[:n]
	}
	return Head(strings.Join(parts, "\n"), bytes)
}
func lineTail(s string, n, cap int) string {
	parts := strings.Split(s, "\n")
	if len(parts) > n {
		parts = parts[len(parts)-n:]
	}
	s = strings.Join(parts, "\n")
	if len(s) > cap {
		start := len(s) - cap
		for start < len(s) && s[start]&0xc0 == 0x80 {
			start++
		}
		s = s[start:]
	}
	return s
}

// Copy returns events whose texts and diffs can be cut, as Trim does, and whose
// files can be given addresses, without changing the ones given. They share what
// is never changed: a diff's lines, lists, questions and the texts themselves.
func Copy(events []Event) []Event {
	events = slices.Clone(events)
	for i := range events {
		e := &events[i]
		if own(&e.User) {
			own(&e.User.More)
			e.User.Files = slices.Clone(e.User.Files)
		}
		if own(&e.Text) {
			own(&e.Text.More)
			e.Text.Links = slices.Clone(e.Text.Links)
			e.Text.BoxLinks = slices.Clone(e.Text.BoxLinks)
		}
		if own(&e.Thinking) {
			own(&e.Thinking.More)
		}
		if own(&e.Call) {
			if own(&e.Call.Command) {
				own(&e.Call.Command.More)
			}
			if own(&e.Call.Proposal) {
				own(&e.Call.Proposal.More)
			}
			if own(&e.Call.Agent) && own(&e.Call.Agent.Prompt) {
				own(&e.Call.Agent.Prompt.More)
			}
			if own(&e.Call.Diff) {
				e.Call.Diff.Files = slices.Clone(e.Call.Diff.Files)
			}
		}
		if own(&e.Result) {
			own(&e.Result.More)
			if own(&e.Result.Approved) {
				own(&e.Result.Approved.More)
			}
			if own(&e.Result.Said) {
				own(&e.Result.Said.More)
			}
			e.Result.Images = slices.Clone(e.Result.Images)
			if own(&e.Result.Diff) {
				e.Result.Diff.Files = slices.Clone(e.Result.Diff.Files)
			}
		}
		if own(&e.Task) {
			own(&e.Task.More)
		}
		if own(&e.Notice) {
			own(&e.Notice.More)
		}
	}
	return events
}

// own makes *p point to a copy, if it points to anything.
func own[T any](p **T) bool {
	if *p == nil {
		return false
	}
	c := **p
	*p = &c
	return true
}

// Trim is applied only after all mapping. The original row remains
// the sole source for fetch, so previews never mutate a previously emitted event.
func Trim(events []Event, key, gen string) {
	TrimWith(events, Handles(key, gen))
}

// Handles names the texts that previews cut, by their row's place.
func Handles(key, gen string) func(EventID, string) string {
	return func(id EventID, field string) string {
		return (Handle{Pos{KeyHash(key), gen, id.Off}, id.N, field}).String()
	}
}

// TrimWith is Trim for a caller whose handles say more.
func TrimWith(events []Event, handle func(EventID, string) string) {
	for i := range events {
		e := &events[i]
		h := func(field string) string { return handle(e.ID, field) }
		if e.User != nil {
			clipBytes(&e.User.Clip, 16<<10, 4<<10, h("text"))
		}
		if e.Text != nil {
			clipBytes(&e.Text.Clip, 16<<10, 16<<10, h("text"))
		}
		if e.Thinking != nil {
			clipChars(&e.Thinking.Clip, 280, h("text"))
		}
		if c := e.Call; c != nil {
			if c.Command != nil {
				clipBytes(c.Command, 2<<10, 2<<10, h("command"))
			}
			if c.Agent != nil && c.Agent.Prompt != nil {
				clipChars(c.Agent.Prompt, 280, h("prompt"))
			}
			if c.Proposal != nil {
				clipBytes(&c.Proposal.Clip, 16<<10, 16<<10, h("proposal"))
			}
			trimDiff(c.Diff, h("diff"))
		}
		if r := e.Result; r != nil {
			s := r.Text
			if r.More != nil {
				r.More = more(s, h("text"))
				r.Text = ""
			} else if Lines(s) > 40 || len(s) > 4<<10 {
				r.Text = lineHead(s, 20, 2<<10)
				r.More = more(s, h("text"))
				r.More.Tail = lineTail(s, 20, 2<<10)
			}
			if r.Approved != nil {
				clipBytes(&r.Approved.Clip, 16<<10, 16<<10, h("approved"))
			}
			if r.Said != nil {
				clipBytes(r.Said, 16<<10, 4<<10, h("said"))
			}
			trimDiff(r.Diff, h("diff"))
		}
		if e.Task != nil {
			clipBytes(&e.Task.Clip, 1<<10, 1<<10, h("text"))
		}
		if e.Notice != nil {
			if e.Notice.Code == "summary" {
				clipChars(&e.Notice.Clip, 280, h("summary"))
			} else if a := e.Notice.Asked; e.Notice.LeftOut == nil && (a == nil || a.What == "command") { // the rest is there in full
				clipBytes(&e.Notice.Clip, 1<<10, 1<<10, h("text"))
			}
		}
	}
}
func trimDiff(d *Diff, h string) {
	if d == nil {
		return
	}
	budget := 120
	for i := range d.Files {
		f := &d.Files[i]
		limit := budget
		if f.Op == "write" && limit > 40 {
			limit = 40
		}
		full, _ := json.Marshal(f)
		total := 0
		for _, hu := range f.Hunks {
			total += len(hu.Lines)
		}
		kept := 0
		hunks := []Hunk{}
		for _, hu := range f.Hunks {
			room := limit - kept
			if room <= 0 {
				break
			}
			if len(hu.Lines) > room {
				hu.Lines = hu.Lines[:room]
			}
			kept += len(hu.Lines)
			hunks = append(hunks, hu)
		}
		f.Hunks = hunks
		budget -= kept
		if total > kept {
			f.More = &More{Bytes: len(full), Lines: total, Handle: h}
		}
	}
}
func Field(e Event, name string) (string, *Diff, bool) {
	switch name {
	case "diff":
		if e.Call != nil {
			return "", e.Call.Diff, e.Call.Diff != nil
		}
		if e.Result != nil {
			return "", e.Result.Diff, e.Result.Diff != nil
		}
	case "command":
		if e.Call != nil && e.Call.Command != nil {
			return e.Call.Command.Text, nil, true
		}
	case "prompt":
		if e.Call != nil && e.Call.Agent != nil && e.Call.Agent.Prompt != nil {
			return e.Call.Agent.Prompt.Text, nil, true
		}
	case "proposal":
		if e.Call != nil && e.Call.Proposal != nil {
			return e.Call.Proposal.Text, nil, true
		}
	case "approved":
		if e.Result != nil && e.Result.Approved != nil {
			return e.Result.Approved.Text, nil, true
		}
	case "said":
		if e.Result != nil && e.Result.Said != nil {
			return e.Result.Said.Text, nil, true
		}
	case "summary":
		if e.Notice != nil && e.Notice.Code == "summary" {
			return e.Notice.Text, nil, true
		}
	case "text":
		if e.User != nil {
			return e.User.Text, nil, true
		}
		if e.Text != nil {
			return e.Text.Text, nil, true
		}
		if e.Thinking != nil {
			return e.Thinking.Text, nil, true
		}
		if e.Result != nil {
			return e.Result.Text, nil, true
		}
		if e.Task != nil {
			return e.Task.Text, nil, true
		}
		if e.Notice != nil {
			return e.Notice.Text, nil, true
		}
	}
	return "", nil, false
}
