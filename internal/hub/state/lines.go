package state

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/transcript"
)

// A box or host agent's line in the list says what it's doing: the tool it's
// using while it works, else the first line of what it last wrote, as for a
// terminal's agent. It's from the box's output, so it's only shown: nothing is
// decided by it. It isn't saved, so a restart of the hub forgets it.

const (
	// lineEvery is how often new lines go to the apps, all of them together.
	lineEvery = 5 * time.Second
	// lineBytes bounds a line's text as the encoder writes it.
	lineBytes = 200
)

// Line is one agent's new line, sent without the rest of the agent.
type Line struct {
	M     string          `json:"m"`
	Term  string          `json:"term"`
	Line2 json.RawMessage `json:"line2"`
}

type activity struct{ step, reply string }

// lines has its own lock, as the hub's live loop writes to it and mustn't wait.
type lines struct {
	mu    sync.Mutex
	every time.Duration // lineEvery
	of    map[string]activity
	fresh map[string]bool // those with news since the last send
}

// Doing takes what a box's agent is doing: the tool it has begun to use, the
// first line of what it wrote, or done, that its turn is over.
func (r *Registry) Doing(box, agent, step, reply string, done bool) {
	k := key("box:"+box, agent)
	l := &r.lines
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.of[k]
	if done {
		a.step = ""
	}
	if step != "" {
		a.step = shownLine(step)
	}
	if reply != "" {
		a.reply = shownLine(reply)
	}
	if a == l.of[k] {
		return
	}
	if len(l.fresh) == 0 {
		time.AfterFunc(l.every, r.sendLines)
	}
	l.of[k], l.fresh[k] = a, true
}

// shownLine is text's first line, safe to show and short.
func shownLine(text string) string {
	line := strings.TrimSpace(strings.ReplaceAll(agentwire.AskDisplay(transcript.FirstLine(text)), "\t", " "))
	line = transcript.Chars(line, 120)
	for encodedSize(line)-2 > lineBytes {
		line = transcript.Chars(line, len([]rune(line))*9/10)
	}
	return line
}

// line is the line2 of the agent at k with status, or nil for none.
func (l *lines) line(k, status string) json.RawMessage {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.of[k]
	text, src := a.reply, "reply"
	if a.step != "" && (status == "working" || text == "") {
		text, src = a.step, "step"
	}
	if text == "" {
		return nil
	}
	out, _ := json.Marshal(map[string]string{"text": text, "src": src})
	return out
}

func (l *lines) forget(k string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.of, k)
	delete(l.fresh, k)
}

// sendLines tells the apps of the lines that changed, as far as the agents
// aren't sent whole meanwhile.
func (r *Registry) sendLines() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines.mu.Lock()
	fresh := make([]string, 0, len(r.lines.fresh))
	for k := range r.lines.fresh {
		fresh = append(fresh, k)
	}
	clear(r.lines.fresh)
	r.lines.mu.Unlock()
	slices.Sort(fresh)
	var out []Line
	size := 0
	flush := func() {
		if len(out) > 0 {
			r.publish(Delta{Lines: out})
			out, size = nil, 0
		}
	}
	for _, k := range fresh {
		a, ok := r.agents[k]
		if !ok {
			continue // not listed yet: it gets its line when it is
		}
		line := r.lines.line(k, a.Status)
		if string(line) == string(a.Line2) {
			continue
		}
		a.Line2 = line
		r.agents[k] = a
		next := Line{a.M, a.Term, line}
		n := encodedSize(next) + 1
		if size+n > maxDelta-1024 {
			flush()
		}
		out, size = append(out, next), size+n
	}
	flush()
}
