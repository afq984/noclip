// Package conv composes pure row parsers with byte cursors and stream discovery.
package conv

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"math"
	"os"
	"time"
)

type Stream struct {
	Key string `json:"key"`
	Gen string `json:"gen"`
	PV  string `json:"pv"`
}
type Liveness struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}
type Reset struct {
	Reason string `json:"reason"`
	Joins  bool   `json:"joins,omitempty"` // boxes: what the app has before the page's start stays
}
type AgentInfo struct {
	AgentID string `json:"agentId"`
	Type    string `json:"type,omitempty"`
	Desc    string `json:"desc,omitempty"`
}

// Subagent says what a subagent's own conversation is, on a page of its end.
type Subagent struct {
	Type   string `json:"type,omitempty"`
	Desc   string `json:"desc,omitempty"`
	Nested bool   `json:"nested,omitempty"` // another subagent started it
}
type Reply struct {
	Stream         Stream               `json:"stream"`
	Liveness       Liveness             `json:"liveness"`
	Events         []transcript.Event   `json:"events"`
	Agents         map[string]AgentInfo `json:"agents,omitzero"`
	Subagent       *Subagent            `json:"subagent,omitempty"`
	PreviousPrompt string               `json:"previousPrompt,omitempty"`
	Start          transcript.Pos       `json:"start"`
	Cursor         transcript.Cursor    `json:"cursor"`
	FromStart      bool                 `json:"fromStart"`
	More           bool                 `json:"more"`
	Reset          *Reset               `json:"reset,omitempty"`
	ChatTimes      *[2]int64            `json:"chatTimes,omitempty"`
}
type Budget struct {
	Bytes int `json:"bytes"`
	// EnvelopeBytes is set by the hub from its actual JSON routing fields.
	EnvelopeBytes int `json:"envelopeBytes,omitempty"`
	Turns         int `json:"turns"`
	ChatTimes     int `json:"chatTimes,omitempty"`
}

func (b Budget) defaults() Budget {
	if b.EnvelopeBytes <= 0 {
		b.EnvelopeBytes = 1024
	}
	if b.Bytes <= 0 || b.Bytes > (64<<10)-b.EnvelopeBytes {
		b.Bytes = (64 << 10) - b.EnvelopeBytes
	}
	if b.Turns <= 0 {
		b.Turns = 3
	}
	return b
}

type Service struct {
	Path, Key  string
	Root       string
	Subagent   bool
	Parser     transcript.Parser
	PV         string
	Liveness   Liveness
	AgentMap   func() map[string]AgentInfo
	Self       func() *Subagent // for a subagent's
	promptHash bool
	// repeated says that another row near this one tells what it does, and more.
	// A page leaves it out.
	repeated func(context.Context, *jsonl.Reader, jsonl.Row) (bool, error)
	// Resolver.Decorate, for this file, and for the page being made: whose
	// request it is, and what each of its rows goes through.
	decorate  func(context.Context) (func([]transcript.Event) []transcript.Event, func())
	ctx       context.Context
	mark      func([]transcript.Event) []transcript.Event
	maxRow    int         // optional test limit
	readBytes func(int64) // optional test accounting, including snapshot/anchor reads
}

func (s Service) version() string {
	if s.PV == "" {
		return claude.Version
	}
	return s.PV
}
func (s Service) row(row jsonl.Row) []transcript.Event {
	if row.TooLarge {
		return []transcript.Event{{ID: transcript.EventID{Off: row.Off}, Kind: "notice", Notice: &transcript.Notice{Code: "row-too-large"}}}
	}
	v, e := transcript.Decode(row.Data)
	if e != nil {
		return nil
	}
	parse := s.Parser
	if parse == nil {
		parse = claude.Parse
	}
	return parse(v, transcript.Context{Off: row.Off, Subagent: s.Subagent, PromptHash: s.promptHash})
}

// shown is a row's events as a page has them, but for their length.
func (s Service) shown(row jsonl.Row) []transcript.Event {
	events := s.row(row)
	if s.mark != nil {
		events = s.mark(events)
	}
	return events
}

// startPage asks what each row of the next page goes through, and returns how to
// end it.
func (s *Service) startPage() (done func()) {
	if s.decorate == nil {
		return func() {}
	}
	s.mark, done = s.decorate(s.context())
	return done
}

// context is the request's whose page is being made.
func (s Service) context() context.Context {
	if s.ctx == nil {
		return context.Background()
	}
	return s.ctx
}

func (s Service) base(r *jsonl.Reader) Reply {
	live := s.Liveness
	if live.State == "" {
		live.State = "exited"
	}
	out := Reply{Stream: Stream{s.Key, r.Gen, s.version()}, Liveness: live, Events: []transcript.Event{}, Start: transcript.Pos{KeyH: transcript.KeyHash(s.Key), Gen: r.Gen}}
	return out
}
func (s Service) cursor(r *jsonl.Reader, off int64) transcript.Cursor {
	a, _ := r.Anchor(off)
	return transcript.Cursor{KeyH: transcript.KeyHash(s.Key), Gen: r.Gen, PV: s.version(), Off: off, Anchor: a}
}
func (s Service) Tail(b Budget) (Reply, error) {
	r, e := s.open()
	if e != nil {
		return Reply{}, e
	}
	defer r.Close()
	return s.backward(r, r.End, b, true)
}
func (s Service) Before(p transcript.Pos, b Budget) (Reply, error) {
	r, e := s.open()
	if e != nil {
		return Reply{}, e
	}
	defer r.Close()
	if p.KeyH != transcript.KeyHash(s.Key) || p.Gen != r.Gen {
		return Reply{}, fmt.Errorf("foreign or rewritten position")
	}
	if p.Off < 0 || p.Off > r.End || !r.IsBoundary(p.Off) {
		return Reply{}, fmt.Errorf("position outside complete file")
	}
	return s.backward(r, p.Off, b, false)
}
func (s Service) backward(r *jsonl.Reader, end int64, b Budget, anchor bool) (Reply, error) {
	b = b.defaults()
	out := s.base(r)
	out.Cursor = s.cursor(r, end)
	out.Start.Off = end
	out.FromStart = end == 0
	// Reserve the largest reset reason even on ordinary pages. Since may add it.
	out.Reset = &Reset{Reason: "truncated"}
	if anchor {
		// Reserve space for an off-page prompt ID in the same frame budget.
		out.PreviousPrompt = (transcript.EventID{Off: math.MaxInt64, N: math.MaxInt}).String()
		out.Subagent = s.self()
	}
	pos, turns := end, 0
	defer s.startPage()()
	agents := s.agents()
	for pos > 0 {
		row, ok, e := r.Prev(pos)
		if e != nil {
			return out, e
		}
		if !ok {
			break
		}
		events, e := s.pageRow(r, row, agents)
		if e != nil {
			return out, e
		}
		if len(events) == 0 && len(out.Events) > 0 {
			// The page only starts earlier, which makes it no bigger. Encoding it
			// again to see that would grow with the square of such rows.
			pos, out.Start.Off, out.FromStart = row.Off, row.Off, row.Off == 0
			continue
		}
		candidate := out
		candidate.Events = append(append([]transcript.Event{}, events...), out.Events...)
		candidate.Start.Off = row.Off
		candidate.FromStart = row.Off == 0
		candidate.Agents = pageAgents(agents, candidate.Events)
		size := replyBytes(candidate) // encoding the page is most of its cost
		if size > b.Bytes && pos != end {
			break
		}
		if size > (64<<10)-b.EnvelopeBytes {
			events = s.smallRow(row, r.Gen)
			candidate.Events = events
			candidate.Agents = pageAgents(agents, events)
			size = replyBytes(candidate)
		}
		out = candidate
		pos = row.Off
		for _, ev := range events {
			if ev.User != nil && ev.User.Source == "prompt" {
				turns++
			}
		}
		if turns >= b.Turns || size >= b.Bytes {
			break
		}
	}
	out.Reset = nil
	out.PreviousPrompt = ""
	setChatTimes(r, &out, b)
	// Nobody writes to a subagent, which is what the prompt is for, and its only one is the first
	// row: the search would read the whole file.
	if anchor && turns == 0 && !s.Subagent {
		var err error
		out.PreviousPrompt, err = s.previousPrompt(r, out.Start.Off)
		return out, err
	}
	return out, nil
}

// Neighboring pages use the same boundary timestamp. Unknown edges are open
// so rows without timestamps cannot make retained messages disappear.
func setChatTimes(r *jsonl.Reader, out *Reply, b Budget) {
	if b.ChatTimes == 0 || out.Start.Off >= out.Cursor.Off {
		return
	}
	boundary := func(off int64) int64 {
		if off == 0 || off >= r.End {
			return 0
		}
		buf := make([]byte, min(r.End-off, 32<<10))
		n, _ := r.ReadAt(buf, off)
		line, _, _ := bytes.Cut(buf[:n], []byte{'\n'})
		v, err := transcript.Decode(line)
		if err != nil {
			return 0
		}
		ts, err := time.Parse(time.RFC3339Nano, v.Get("timestamp").String())
		if err != nil {
			return 0
		}
		return ts.UnixMilli()
	}
	start, end := boundary(out.Start.Off), boundary(out.Cursor.Off)
	if end != 0 && start > end {
		start = 0
	}
	out.ChatTimes = &[2]int64{start, end}
}

func (s Service) Since(c transcript.Cursor, b Budget) (Reply, error) {
	r, e := s.open()
	if os.IsNotExist(e) {
		out := s.Empty(c)
		return out, nil
	}
	if e != nil {
		return Reply{}, e
	}
	defer r.Close()
	out := s.base(r)
	reason := ""
	switch {
	case c.KeyH != transcript.KeyHash(s.Key):
		reason = "foreign"
	case c.Legacy || c.PV != s.version():
		reason = "version"
	case c.Gen != r.Gen && !(c.Gen == "" && c.Off == 0):
		reason = "rewritten"
	case r.Size < c.Off:
		reason = "truncated"
	default:
		a, e := r.Anchor(c.Off)
		if e != nil || a != c.Anchor {
			reason = "rewritten"
		}
	}
	if reason != "" {
		out, e = s.backward(r, r.End, b, true)
		out.Reset = &Reset{Reason: reason}
		return out, e
	}
	b = b.defaults()
	off := c.Off
	out.Start.Off = off
	out.Cursor = s.cursor(r, off)
	out.FromStart = off == 0
	out.More = off < r.End
	out.Subagent = s.self() // the page may have come before it was known
	defer s.startPage()()
	agents := s.agents()
	size := 0 // of the page, once a row is taken in
	for off < r.End {
		row, ok, e := r.Next(off)
		if e != nil {
			return out, e
		}
		if !ok {
			break
		}
		events, e := s.pageRow(r, row, agents)
		if e != nil {
			return out, e
		}
		if len(events) == 0 && len(out.Events) > 0 {
			// Only the cursor and More change, so only their bytes are counted.
			next, more := s.cursor(r, row.Next), row.Next < r.End
			size += replyBytes(Reply{Cursor: next, More: more}) - replyBytes(Reply{Cursor: out.Cursor, More: out.More})
			if size <= b.Bytes {
				out.Cursor, out.More, off = next, more, row.Next
			}
			if size >= b.Bytes || off-c.Off >= jsonl.RawBudget {
				break
			}
			continue
		}
		candidate := out
		candidate.Events = append(append([]transcript.Event{}, out.Events...), events...)
		candidate.Cursor = s.cursor(r, row.Next)
		candidate.More = row.Next < r.End
		candidate.Agents = pageAgents(agents, candidate.Events)
		size = replyBytes(candidate)
		if size > b.Bytes && off != c.Off {
			break
		}
		if size > (64<<10)-b.EnvelopeBytes {
			candidate.Events = s.smallRow(row, r.Gen)
			candidate.Agents = pageAgents(agents, candidate.Events)
			size = replyBytes(candidate)
		}
		out = candidate
		off = row.Next
		if size >= b.Bytes || off-c.Off >= jsonl.RawBudget {
			break
		}
	}
	setChatTimes(r, &out, b)
	return out, nil
}
func (s Service) Header() (Stream, error) {
	out := Stream{Key: s.Key, PV: s.version()}
	if s.Path == "" {
		return out, nil
	}
	r, e := s.open()
	if os.IsNotExist(e) {
		return out, nil
	}
	if e != nil {
		return out, e
	}
	defer r.Close()
	out.Gen = r.Gen
	return out, nil
}

func (s Service) open() (*jsonl.Reader, error) {
	path, e := s.path()
	if e != nil {
		return nil, e
	}
	r, e := jsonl.Open(path)
	if e != nil {
		return nil, e
	}
	if s.maxRow > 0 {
		r.Max = s.maxRow
	}
	if s.readBytes != nil {
		s.readBytes(r.ReadBytes)
		r.OnRead = s.readBytes
	}
	return r, nil
}

func (s Service) path() (string, error) {
	path := s.Path
	if s.Root != "" {
		var e error
		path, e = jsonl.Contained(s.Root, path)
		if e != nil {
			return "", e
		}
	}
	return path, nil
}
func replyBytes(v any) int {
	b, e := json.Marshal(v)
	if e != nil {
		panic(e)
	}
	return len(b)
}

func (s Service) agents() map[string]AgentInfo {
	if s.AgentMap != nil {
		return s.AgentMap()
	}
	return nil
}

func (s Service) self() *Subagent {
	if s.Self != nil {
		return s.Self()
	}
	return nil
}

// Agent metadata travels with the calls on this page, not the entire session.
func pageAgents(all map[string]AgentInfo, events []transcript.Event) map[string]AgentInfo {
	var out map[string]AgentInfo
	for _, ev := range events {
		call := ""
		if ev.Call != nil {
			call = ev.Call.CallID
		}
		if ev.Result != nil {
			call = ev.Result.CallID
		}
		if ev.Task != nil {
			call = ev.Task.CallID
		}
		if a, ok := all[call]; ok {
			if out == nil {
				out = map[string]AgentInfo{}
			}
			a.Type = transcript.Chars(a.Type, 80)
			a.Desc = transcript.Chars(a.Desc, 160)
			out[call] = a
		}
	}
	return out
}
