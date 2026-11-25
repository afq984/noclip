// Package conv composes pure row parsers with byte cursors and stream discovery.
package conv

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/redact"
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
	RV  string `json:"rv"`
}
type Liveness struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}
type Reset struct {
	Reason string `json:"reason"`
}
type AgentInfo struct {
	AgentID string `json:"agentId"`
	Type    string `json:"type,omitempty"`
	Desc    string `json:"desc,omitempty"`
}
type Reply struct {
	Filter         string               `json:"filter,omitempty"`
	Stream         Stream               `json:"stream"`
	Liveness       Liveness             `json:"liveness"`
	Events         []transcript.Event   `json:"events"`
	Agents         map[string]AgentInfo `json:"agents,omitzero"`
	PreviousPrompt string               `json:"previousPrompt,omitempty"`
	Start          transcript.Pos       `json:"start"`
	Cursor         transcript.Cursor    `json:"cursor"`
	FromStart      bool                 `json:"fromStart"`
	More           bool                 `json:"more"`
	Reset          *Reset               `json:"reset,omitempty"`
	ChatTimes      *[2]int64            `json:"chatTimes,omitempty"`
}
type Budget struct {
	Bytes  int    `json:"bytes"`
	Slots  int    `json:"slots,omitempty"`
	Filter string `json:"-"`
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
	if b.Slots <= 0 {
		b.Slots = 50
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
	Redactor   transcript.Redactor
	Liveness   Liveness
	AgentMap   func() map[string]AgentInfo
	promptHash bool
	maxRow     int         // optional test limit
	readBytes  func(int64) // optional test accounting, including snapshot/anchor reads
}

func (s Service) versions() (string, string) {
	pv := s.PV
	if pv == "" {
		pv = claude.Version
	}
	rv := redact.Version
	if s.Redactor != nil {
		rv = s.Redactor.Version()
	}
	return pv, rv
}
func (s Service) row(row jsonl.Row) []transcript.Event {
	if row.TooLarge {
		return []transcript.Event{{ID: transcript.EventID{Off: row.Off}, Kind: "notice", Notice: &transcript.Notice{Code: "row-too-large"}}}
	}
	v, e := transcript.Decode(row.Data)
	if e != nil {
		return nil
	}
	transcript.Redact(v, s.Redactor)
	parse := s.Parser
	if parse == nil {
		parse = claude.Parse
	}
	return parse(v, transcript.Context{Off: row.Off, Subagent: s.Subagent, PromptHash: s.promptHash})
}
func (s Service) base(r *jsonl.Reader) Reply {
	pv, rv := s.versions()
	live := s.Liveness
	if live.State == "" {
		live.State = "exited"
	}
	out := Reply{Stream: Stream{s.Key, r.Gen, pv, rv}, Liveness: live, Events: []transcript.Event{}, Start: transcript.Pos{KeyH: transcript.KeyHash(s.Key), Gen: r.Gen}}
	return out
}
func (s Service) cursor(r *jsonl.Reader, off int64) transcript.Cursor {
	pv, rv := s.versions()
	a, _ := r.Anchor(off)
	return transcript.Cursor{KeyH: transcript.KeyHash(s.Key), Gen: r.Gen, PV: pv, RV: rv, Off: off, Anchor: a}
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
	out.Filter = b.Filter
	out.Cursor = s.cursor(r, end)
	out.Start.Off = end
	out.FromStart = end == 0
	// Reserve the largest reset reason even on ordinary pages. Since may add it.
	out.Reset = &Reset{"truncated"}
	if anchor {
		// Reserve space for an off-page prompt ID in the same frame budget.
		out.PreviousPrompt = (transcript.EventID{Off: math.MaxInt64, N: math.MaxInt}).String()
	}
	pos, turns := end, 0
	chatLimit := int64(jsonl.RawBudget)
	agents := s.agents()
	for pos > 0 {
		row, ok, e := r.Prev(pos)
		if e != nil {
			return out, e
		}
		if !ok {
			break
		}
		events := s.filteredRow(row, r.Gen, agents, b.Filter)
		if b.Filter == "chat" && len(events) == 0 {
			pos = row.Off
			out.Start.Off = pos
			out.FromStart = pos == 0
			if end-pos >= chatLimit {
				break
			}
			continue
		}
		candidate := out
		candidate.Events = append(append([]transcript.Event{}, events...), out.Events...)
		candidate.Start.Off = row.Off
		candidate.FromStart = row.Off == 0
		candidate.Agents = pageAgents(agents, candidate.Events)
		if (replyBytes(candidate) > b.Bytes || b.Filter == "chat" && countSlots(candidate.Events) > b.Slots) && pos != end {
			break
		}
		if b.Filter != "chat" && replyBytes(candidate) > (64<<10)-b.EnvelopeBytes {
			events = s.smallRow(row, r.Gen)
			candidate.Events = events
			candidate.Agents = pageAgents(agents, events)
		}
		out = candidate
		pos = row.Off
		for _, ev := range events {
			if ev.User != nil && ev.User.Source == "prompt" {
				turns++
			}
		}
		if anchor && b.Filter == "chat" && chatLimit == jsonl.RawBudget && hasOwnerSlot(out.Events) {
			chatLimit = 2 << 20
		}
		if turns >= b.Turns || replyBytes(out) >= b.Bytes || b.Filter == "chat" && (end-pos >= chatLimit || countSlots(out.Events) >= b.Slots) {
			break
		}
	}
	out.Reset = nil
	out.PreviousPrompt = ""
	setChatTimes(r, &out, b)
	if anchor && turns == 0 && b.Filter != "chat" {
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
		out.Filter = b.Filter
		return out, nil
	}
	if e != nil {
		return Reply{}, e
	}
	defer r.Close()
	out := s.base(r)
	out.Filter = b.Filter
	pv, rv := s.versions()
	reason := ""
	switch {
	case c.KeyH != transcript.KeyHash(s.Key):
		reason = "foreign"
	case c.PV != pv || c.RV != rv:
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
		out.Reset = &Reset{reason}
		return out, e
	}
	b = b.defaults()
	off := c.Off
	out.Start.Off = off
	out.Cursor = s.cursor(r, off)
	out.FromStart = off == 0
	out.More = off < r.End
	agents := s.agents()
	for off < r.End {
		row, ok, e := r.Next(off)
		if e != nil {
			return out, e
		}
		if !ok {
			break
		}
		events := s.filteredRow(row, r.Gen, agents, b.Filter)
		candidate := out
		candidate.Events = append(append([]transcript.Event{}, out.Events...), events...)
		candidate.Cursor = s.cursor(r, row.Next)
		candidate.More = row.Next < r.End
		candidate.Agents = pageAgents(agents, candidate.Events)
		if (replyBytes(candidate) > b.Bytes || b.Filter == "chat" && countSlots(candidate.Events) > b.Slots) && off != c.Off {
			break
		}
		if b.Filter != "chat" && replyBytes(candidate) > (64<<10)-b.EnvelopeBytes {
			candidate.Events = s.smallRow(row, r.Gen)
			candidate.Agents = pageAgents(agents, candidate.Events)
		}
		out = candidate
		off = row.Next
		if replyBytes(out) >= b.Bytes || off-c.Off >= jsonl.RawBudget || b.Filter == "chat" && countSlots(out.Events) >= b.Slots {
			break
		}
	}
	setChatTimes(r, &out, b)
	return out, nil
}
func (s Service) Header() (Stream, error) {
	pv, rv := s.versions()
	out := Stream{Key: s.Key, PV: pv, RV: rv}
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
