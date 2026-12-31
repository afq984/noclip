package state

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/transcript"
)

// A box or host agent's line in the list says what it's doing: the tool it's
// using while it works, else the first line of what it last wrote, as for a
// terminal's agent. While it works, what it wrote in an earlier turn isn't
// shown: it would read as if the agent had finished. The line is from the box's
// output, so it's only shown: nothing is decided by it. It isn't saved: after a restart it is read again from the end of
// the session's file (Recalled).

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

// recalled is when a run of an agent that the hub found as it is was last at
// work, and when it asked its open questions, by their IDs.
type recalled struct {
	run   string
	at    int64
	asked map[string]int64
}

// Recalled takes what a box's agent did last before this hub, as its session's
// file has it: its line, and when, and when it asked what's still open. What the
// hub has seen itself wins.
func (r *Registry) Recalled(box, agent, run, step, reply string, at int64, asked map[string]int64) {
	k := key("box:"+box, agent)
	r.mu.Lock()
	defer r.mu.Unlock()
	a, listed := r.agents[k]
	// A change that the hub has seen may have begun a turn: the file's step can
	// be of the one before.
	if listed && a.Since != 0 {
		step = ""
	}
	l := &r.lines
	l.mu.Lock()
	said := l.of[k]
	if said.run == "" {
		said.run, said.step = run, shownLine(step)
	}
	// Of a turn that the file doesn't show to be the one it's in, if it's in one.
	if said.reply == "" {
		said.reply, said.ended = shownLine(reply), true
	}
	l.of[k] = said
	l.mu.Unlock()
	r.recalled[k] = recalled{run, at, asked}
	if !listed {
		return // it gets them when it is
	}
	old := a
	r.date(k, &a)
	r.lines.settle(k, a)
	a.Line2 = r.lines.line(k, a)
	if !reflect.DeepEqual(old, a) {
		r.agents[k] = a
		r.publish(Delta{Upsert: []hub.Agent{a}})
	}
}

// date gives an agent and its open questions the times that they don't have,
// from what was recalled of its run. One that waits has done so since its oldest
// question. One at work gets none: the app counts how long from its turn's
// start, which the file's last row isn't. r.mu is held.
func (r *Registry) date(k string, a *hub.Agent) {
	was, ok := r.recalled[k]
	if !ok || a.Driver == nil || a.Driver.Run != was.run {
		return
	}
	cloned := false
	for i, q := range a.Questions {
		if q.Since != 0 || was.asked[q.ID] == 0 {
			continue
		}
		if !cloned { // the listed agent has the old ones
			a.Questions, cloned = slices.Clone(a.Questions), true
		}
		a.Questions[i].Since = was.asked[q.ID]
	}
	switch {
	case a.Since != 0:
		return
	case resting(*a):
		a.Since = was.at
	case a.Status == "blocked" && len(a.Questions) > 0:
		a.Since = a.Questions[0].Since
	}
	if a.AsOf == 0 {
		a.AsOf = a.Since
	}
}

// A step is of one run, and of its turn: it's forgotten when either is over,
// while a reply stays, marked as of a turn that has ended.
type activity struct {
	run, step, reply string
	ended            bool // the reply's turn
}

// lines has its own lock, as the hub's live loop writes to it and mustn't wait.
type lines struct {
	mu    sync.Mutex
	every time.Duration // lineEvery
	of    map[string]activity
	fresh map[string]bool // those with news since the last send
	armed bool            // a send is due
}

// Doing takes what a run of a box's agent is doing: the tool it has begun to use, the
// first line of what it wrote, or done, that its turn is over.
func (r *Registry) Doing(box, agent, run, step, reply string, done bool) {
	k := key("box:"+box, agent)
	l := &r.lines
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.of[k]
	if a.run != run {
		a.run, a.step, a.ended = run, "", true
	}
	if done {
		a.step, a.ended = "", true
	}
	if step != "" {
		a.step = shownLine(step)
	}
	if reply != "" {
		a.reply, a.ended = shownLine(reply), false
	}
	if a == l.of[k] {
		return
	}
	if !l.armed {
		l.armed = true
		time.AfterFunc(l.every, r.sendLines)
	}
	l.of[k], l.fresh[k] = a, true
}

// shownLine is text's first line, safe to show and short.
func shownLine(text string) string {
	// AskDisplay first, as it makes a lone carriage return end a line.
	line := strings.TrimSpace(strings.ReplaceAll(transcript.FirstLine(agentwire.AskDisplay(text)), "\t", " "))
	line = transcript.Chars(line, 120)
	for encodedSize(line)-2 > lineBytes {
		line = transcript.Chars(line, len([]rune(line))*9/10)
	}
	return line
}

// line is the line2 of the agent a at k, or nil for none.
func (l *lines) line(k string, a hub.Agent) json.RawMessage {
	l.mu.Lock()
	defer l.mu.Unlock()
	is := l.of[k]
	text, src := is.reply, "reply"
	if !resting(a) {
		if is.step != "" {
			text, src = is.step, "step"
		} else if is.ended {
			return nil
		}
	}
	if text == "" {
		return nil
	}
	out, _ := json.Marshal(map[string]string{"text": text, "src": src})
	return out
}

// resting says that no turn of a's is open. It can wait even so: for the answer to the question that
// its last turn ended with.
func resting(a hub.Agent) bool {
	return a.Status != "working" && (a.Status != "blocked" || a.Turn == "" && len(a.Questions) == 0)
}

// settle ends k's turn if, as its records have it, that is over.
func (l *lines) settle(k string, a hub.Agent) {
	if resting(a) || a.Driver != nil && a.Driver.Run != l.run(k) {
		l.stop(k)
		l.mu.Lock()
		defer l.mu.Unlock()
		if said, ok := l.of[k]; ok {
			said.ended = true
			l.of[k] = said
		}
	}
}

func (l *lines) run(k string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.of[k].run
}

// stop forgets k's step.
func (l *lines) stop(k string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a, ok := l.of[k]; ok {
		a.step = ""
		l.of[k] = a
	}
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
	r.lines.armed = false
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
		line := r.lines.line(k, a)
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
