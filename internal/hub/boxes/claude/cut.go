package claude

import (
	"strings"

	"github.com/afq984/noclip/internal/transcript"
)

// What a view keeps of a text of the file, so that a huge row costs no more
// memory than this. The last line tells the user: unlike a preview's `more`,
// what it leaves out can't be fetched.
const (
	textBound = 1 << 20
	cutMark   = "… cut here: the rest is only in Claude Code's own file"
)

// cut bounds the texts of events, which it changes. What it shortens are new
// strings, as a part of the old one would keep all of it.
func cut(events []transcript.Event) []transcript.Event {
	for _, e := range events {
		var texts []*string
		var diff *transcript.Diff
		if u := e.User; u != nil {
			if len(u.Text) > textBound {
				u.Parts = nil // they are pieces of the whole text, and would keep it
			}
			texts = append(texts, &u.Text)
		}
		if x := e.Text; x != nil {
			texts = append(texts, &x.Text)
		}
		if x := e.Thinking; x != nil {
			texts = append(texts, &x.Text)
		}
		if c := e.Call; c != nil {
			diff = c.Diff
			texts = append(texts, &c.Title, &c.Path, &c.To, &c.Query, &c.Where, &c.URL)
			if c.Command != nil {
				texts = append(texts, &c.Command.Text)
			}
			if a := c.Agent; a != nil {
				texts = append(texts, &a.Type, &a.Desc)
				if a.Prompt != nil {
					texts = append(texts, &a.Prompt.Text)
				}
			}
		}
		if r := e.Result; r != nil {
			diff = r.Diff
			texts = append(texts, &r.Text)
			for i := range r.Answers {
				texts = append(texts, &r.Answers[i].Question, &r.Answers[i].Answer)
			}
		}
		if x := e.Task; x != nil {
			texts = append(texts, &x.Text)
		}
		if x := e.Notice; x != nil {
			texts = append(texts, &x.Text)
		}
		for _, s := range texts {
			if len(*s) > textBound {
				*s = transcript.Head(*s, textBound) + "\n" + cutMark
			}
		}
		cutDiff(diff)
	}
	return events
}

// cutDiff takes all of a diff's lines as one text.
func cutDiff(d *transcript.Diff) {
	if d == nil {
		return
	}
	size := 0
	for _, f := range d.Files {
		for _, h := range f.Hunks {
			for _, line := range h.Lines {
				size += len(line) + 1
			}
		}
	}
	if size <= textBound+1 { // the last line has no newline
		return
	}
	room, full := textBound, false
	for i := range d.Files {
		f := &d.Files[i]
		hunks := []transcript.Hunk{}
		for _, h := range f.Hunks {
			if full {
				break
			}
			var lines []string
			for _, line := range h.Lines {
				if len(line) > room {
					if part := transcript.Head(line, room); part != "" {
						lines = append(lines, strings.Clone(part))
					}
					lines, full = append(lines, " "+cutMark), true
					break
				}
				lines, room = append(lines, strings.Clone(line)), room-len(line)-1
			}
			h.Lines = lines
			hunks = append(hunks, h)
		}
		f.Hunks = hunks
	}
}
