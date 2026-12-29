package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/channel"
)

func (x *connection) chatRequest(t, id, m, term string, req map[string]json.RawMessage) bool {
	switch t {
	case "chat.set", "chat.send", "chat.answer", "chat.cancel", "chat.delete", "chat.seen", "chat.get", "chat.history":
	default:
		return false
	}
	if x.s.Chat == nil {
		x.err(id, "chat_unavailable")
		return true
	}
	s := x.s.Chat
	c := s.Chat()
	ctx := x.ctx
	a, _, _ := x.s.State.Get(m, term)
	if a.Term == "" {
		a.M, a.Term = m, term
	}
	ref := hub.AgentRef{M: m, Term: term}
	msg := get[string](req, "msg")
	cid := get[string](req, "cid")
	var err error
	switch t {
	case "chat.set":
		var on *bool
		if json.Unmarshal(req["on"], &on) != nil || on == nil || m == "" || term == "" {
			err = agentwire.Refuse("bad_request")
			break
		}

		err = s.SetChat(ctx, a, x.device, *on)
		if err == nil {
			x.reply(id, map[string]any{"t": "ok"}, 0)
		}
	case "chat.send":
		var data agentwire.Send
		if err = decodeRequest(req, &data); err != nil {
			break
		}
		// Construct the allowed device request explicitly. Socket-only fields
		// are never forwarded through this entry point.
		var result channel.Message
		result, err = s.SendOwner(ctx, a, x.device, agentwire.Send{CID: cid, Body: data.Body, Attachments: data.Attachments, ReplyTo: data.ReplyTo})
		if err == nil {
			x.reply(id, x.chatFrame(result), 0)
		}
	case "chat.answer":
		var data struct {
			Picks []int
			Text  string
		}
		if err = decodeRequest(req, &data); err != nil {
			break
		}
		var result channel.Message
		result, err = s.AnswerOwner(ctx, x.device, cid, agentwire.ChatAnswer{To: msg, Picks: data.Picks, Text: data.Text})
		if err == nil {
			x.reply(id, x.chatFrame(result), 0)
		}
	case "chat.cancel":
		var result channel.Message
		result, err = c.Cancel(ctx, msg)
		if err == nil {
			x.reply(id, x.chatFrame(result), 0)
		}
	case "chat.delete":
		var deleted []channel.Deleted
		deleted, err = c.Delete(ctx, msg, get[string](req, "thread"))
		if err == nil {
			s.Signal()
			x.reply(id, map[string]any{"t": "ok", "deleted": len(deleted)}, 0)
			for _, d := range deleted {
				split := strings.LastIndexByte(d.Peer, '/')
				if split <= 0 || split == len(d.Peer)-1 {
					continue
				}
				machine, terminal := d.Peer[:split], d.Peer[split+1:]
				if coord, ok := x.s.Coords.Get(machine); ok {
					call, done := context.WithTimeout(ctx, time.Second)
					_ = coord.Call(call, "files.delete", map[string]string{"term": terminal, "msg": d.Msg}, nil)
					done()
				}
			}
		}
	case "chat.seen":
		err = c.Seen(ctx, ref, get[string](req, "upTo"))
	case "chat.get":
		ids := get[[]string](req, "msgs")
		if len(ids) > pageChatRefBatch || ids == nil {
			err = agentwire.Refuse("bad_request")
			break
		}
		if raw, ok := req["peer"]; ok {
			var scope struct{ M, Key string }
			if json.Unmarshal(raw, &scope) != nil || scope.M == "" || scope.Key == "" {
				err = agentwire.Refuse("bad_request")
				break
			}
			var facts []channel.PeerMessage
			facts, err = x.peerChat(scope.M, scope.Key, ids)
			if err == nil {
				records, missing := fitPeerChat(facts, 60<<10)
				x.reply(id, map[string]any{"t": "chat.page", "msgs": []any{},
					"peerChat": records, "more": len(missing) != 0}, 3)
			}
			break
		}
		var rows []channel.Message
		rows, err = c.Get(ctx, ids)
		if err == nil {
			x.chatPage(id, rows, false, false, 0)
		}
	case "chat.history":
		var rows []channel.Message
		var more, bounded bool
		before, limit := get[string](req, "before"), get[int](req, "limit")
		skipTails := get[[]string](req, "skipTails")
		switch window := get[*channel.HistoryWindow](req, "window"); {
		case get[bool](req, "tail"):
			rows, more, err = c.HistoryTail(ctx, ref, get[string](req, "conv"), before, limit)
		case window != nil:
			rows, more, bounded, err = c.WindowHistory(ctx, ref, *window, before, limit, skipTails)
		default:
			rows, more, err = c.HistoryPage(ctx, ref, get[*string](req, "conv"), before, limit, skipTails)
		}
		if err == nil {
			x.chatPage(id, rows, more, bounded, 3)
		}
	}
	if err != nil && id != "" {
		var unavailable channel.Unavailable
		var refusal *agentwire.Refusal
		switch {
		case errors.As(err, &unavailable):
			x.reply(id, map[string]any{"t": "err", "code": "chat_unavailable", "detail": map[string]string{"reason": unavailable.Reason}}, 0)
		case errors.As(err, &refusal):
			x.err(id, refusal.Code)
		default:
			x.err(id, "internal")
		}
	}
	return true
}

const pageChatBudget = 4 << 10
const pageChatRefBatch = 50

func (x *connection) peerChat(machine, key string, ids []string) ([]channel.PeerMessage, error) {
	if x.s.Chat == nil || len(ids) == 0 || machine == "" || key == "" {
		return nil, nil
	}
	facts, err := x.s.Chat.Chat().PeerMessages(x.ctx, machine, key, ids)
	if err != nil || len(facts) == 0 {
		return facts, err
	}
	labels := channel.Labels(machine, x.s.State.All())
	for i := range facts {
		p := &facts[i]
		p.To = agentwire.CleanLabel(labels[p.Recipient])
		if p.To == "" {
			p.To = agentwire.Clip(strings.TrimPrefix(p.Recipient, "agent:"+machine+"/"), 32)
		}
	}
	return facts, nil
}

func (x *connection) pagePeerChat(machine, key string, page map[string]json.RawMessage, budget int) []string {
	if x.s.Chat == nil {
		return nil
	}
	events := get[[]struct {
		Channel *struct {
			Msgs []struct {
				Msg   string
				Owner bool
			}
		}
	}](page, "events")
	var ids []string
	for _, ev := range events {
		if ev.Channel == nil {
			continue
		}
		for _, m := range ev.Channel.Msgs {
			if !m.Owner {
				ids = append(ids, m.Msg)
			}
		}
	}
	facts, err := x.peerChat(machine, key, ids)
	if err != nil {
		return nil
	}
	records, missing := fitPeerChat(facts, budget)
	if len(records) > 0 {
		page["peerChat"], _ = json.Marshal(records)
	}
	return missing
}

func fitPeerChat(facts []channel.PeerMessage, budget int) (map[string]json.RawMessage, []string) {
	records := map[string]json.RawMessage{}
	var missing []string
	size := len(`,"peerChat":{}`)
	for _, fact := range facts {
		row, _ := json.Marshal(fact)
		key, _ := json.Marshal(fact.Msg)
		// Count both the field name and the enclosing JSON syntax.
		n := len(key) + len(row) + 1
		if len(records) != 0 {
			n++
		}
		if size+n > budget {
			missing = append(missing, fact.Msg)
			continue
		}
		records[fact.Msg] = row
		size += n
	}
	return records, missing
}

type attachment struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Media  string `json:"media"`
	Kind   string `json:"kind"`
	Bytes  int64  `json:"bytes"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Frames int    `json:"frames,omitempty"`
	URL    string `json:"url"`
}

type chatMessage struct {
	channel.Message
	Attachments []attachment `json:"attachments"`
}

func (x *connection) attachments(files []agentwire.File) []attachment {
	result := make([]attachment, 0, len(files))
	for _, f := range files {
		kind := "text"
		if strings.HasPrefix(f.Media, "image/") {
			kind = "image"
		}
		result = append(result, attachment{f.Blob, agentwire.FilenameDisplay(f.Name), f.Media, kind, f.Bytes, f.Width, f.Height, f.Frames, x.blobURL(f.Blob)})
	}
	return result
}

func (x *connection) chatFrame(m channel.Message) map[string]any {
	return map[string]any{"t": "chat.msg", "version": m.Version, "msg": chatMessage{m, x.attachments(m.Attachments)}}
}

func (x *connection) chatPage(id string, rows []channel.Message, more, bounded bool, priority int) {
	msgs := make([]chatMessage, 0, len(rows))
	size := 2 // JSON array brackets
	for _, m := range rows {
		row := chatMessage{m, x.attachments(m.Attachments)}
		raw, _ := json.Marshal(row)
		// Reserve space for the envelope. Advance using the last transmitted row.
		if len(msgs) > 0 && size+1+len(raw) >= 60<<10 {
			more, bounded = true, false
			break
		}
		size += 1 + len(raw)
		msgs = append(msgs, row)
	}
	x.reply(id, map[string]any{"t": "chat.page", "msgs": msgs, "more": more, "bounded": bounded}, priority)
}

func (x *connection) resumeChat(req map[string]json.RawMessage) {
	if x.s.Chat == nil {
		return
	}
	p := get[struct{ Since *int64 }](req, "chat")
	x.chatPaused = false
	sent := x.chatVersion
	x.chatVersion = 0
	current, err := x.s.Chat.Chat().Version(x.ctx)
	if err != nil {
		return
	}
	x.chatVersion = current
	if p.Since != nil && *p.Since >= 0 && *p.Since <= current {
		x.chatVersion = *p.Since
	}
	if x.resumed {
		x.chatVersion = sent // a later resume neither moves the hub's place nor skips to the end
	}
	x.out.push(map[string]any{"t": "chat.ready", "since": x.chatVersion}, 0)
}

func (x *connection) catchupChat() {
	if x.s.Chat == nil || x.chatPaused {
		return
	}
	c := x.s.Chat.Chat()
	rows, more, err := c.Since(x.ctx, x.chatVersion)
	if err != nil {
		return
	}
	for _, m := range rows {
		x.out.push(x.chatFrame(m), 0)
		x.chatVersion = m.Version
	}
	if more {
		x.chatPaused = true
		x.out.push(map[string]any{"t": "chat.more", "since": x.chatVersion}, 0)
	}
}

func (s *Server) RefreshChat(ctx context.Context) {
	if s.Chat == nil {
		return
	}
	for _, a := range s.State.All() {
		if a.Stale || !s.State.Ready(a.M) {
			continue
		}
		view, n, q, line, err := s.Chat.AgentChat(ctx, a)
		if err == nil {
			s.State.SetChat(a.M, a.Term, view, n, q, line)
		}
	}
}
