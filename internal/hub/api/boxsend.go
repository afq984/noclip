package api

// Messages to box agents (api.md §2.9): box.send, and the states that follow.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub/boxes"
)

// maxVersion is the highest number that a browser holds exactly.
const maxVersion = 1<<53 - 1

// startedAfter holds back the news that an agent began to work on a message. The
// app then takes its own copy away, so the conversation has to show it first.
const startedAfter = 300 * time.Millisecond

type boxSendState struct {
	T string `json:"t"`
	boxes.SendState
}

func sendState(s boxes.SendState) boxSendState { return boxSendState{"box.send.state", s} }

// refuseSend answers a box.send without a saved state. With again, the app
// posts the same message once more later.
func (x *connection) refuseSend(id, code string, again bool) {
	out := map[string]any{"t": "err", "code": code, "msg": code}
	if again {
		out["retry"] = true
	}
	x.reply(id, out, 0)
}

func (x *connection) boxSend(id string, req map[string]json.RawMessage) {
	aim := get[struct {
		Run, Turn, Question string
		Seen                *int64
	}](req, "aim")
	payload := get[struct {
		Text, Key string
		Blocks    json.RawMessage
		Comments  json.RawMessage
		Answers   []agentwire.Answer
		Approve   bool
	}](req, "payload")
	q := boxes.Send{Device: x.device, RID: get[string](req, "rid"), Box: get[string](req, "box"), Agent: get[string](req, "agent"),
		Kind: get[string](req, "kind"), Run: aim.Run, Turn: aim.Turn, Question: aim.Question, Seen: aim.Seen,
		Text: payload.Text, Answers: payload.Answers, Approve: payload.Approve, Blocks: payload.Blocks,
		Comments: payload.Comments}
	_, m := req["m"]
	_, term := req["term"]
	held := json.Unmarshal(req["heldMs"], &q.HeldMS)
	if get[bool](req, "resume") {
		if x.s.Boxes != nil {
			q.Resume, q.AcceptIncompleteScan = x.s.Boxes.Resume, get[bool](req, "acceptIncompleteScan")
		}
		if q.Resume == nil {
			x.err(id, "not_supported")
			return
		}
	}
	switch {
	case x.s.Boxes == nil || m || term || held != nil || (q.Kind == "interrupt") != (payload.Key == "Escape"):
		x.err(id, "bad_request")
		return
	case x.s.Boxes.Off != "":
		x.refuseSend(id, "box_unavailable", true)
		return
	case !x.limit(false):
		x.refuseSend(id, "rate_limited", true)
		return
	}
	if q.Kind == "text" && (q.Blocks != nil || q.Resume != nil) { // a resume takes as long as files may
		x.sendSlow(id, q)
	} else if q.Kind == "interrupt" || q.Kind == "ask" { // it can wait for a moment, which mustn't hold up the connection
		go x.saveBoxSend(x.ctx, id, q)
	} else {
		x.saveBoxSend(x.ctx, id, q)
	}
}

// Keep reading pongs and other requests while files are copied or an agent is
// resumed. A phone can reconnect and retry before this attempt finishes. Only the hub's
// shutdown or the deadline (inside the app's 35 seconds) cancels it.
func (x *connection) sendSlow(id string, q boxes.Send) {
	s := x.s
	key := [2]string{q.Device, q.RID}
	s.connMu.Lock()
	if s.closed {
		s.connMu.Unlock()
		return
	}
	if s.fileSends[key] != nil {
		s.connMu.Unlock()
		// The first request can still be saved.
		x.refuseSend(id, "outcome_unknown", true)
		return
	}
	if s.fileSends == nil {
		s.fileSends = make(map[[2]string]context.CancelFunc)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	s.fileSends[key] = cancel
	s.connWG.Go(func() {
		defer func() {
			cancel()
			s.connMu.Lock()
			delete(s.fileSends, key)
			s.connMu.Unlock()
		}()
		x.saveBoxSend(ctx, id, q)
	})
	s.connMu.Unlock()
}

func (x *connection) saveBoxSend(ctx context.Context, id string, q boxes.Send) {
	s, err := x.s.Boxes.Send(ctx, q, x.s.Limits.TextBytes, x.s.Limits.PerAgent)
	if err == nil {
		x.reply(id, sendState(s), 0)
		return
	}
	if refused, ok := errors.AsType[boxes.ResumeRefused](err); ok {
		x.reply(id, x.s.sendNotResumed(q, refused.Err), 0)
		return
	}
	code, again := boxes.SendCode(err)
	if code == "internal" {
		log.Printf("box %s: message not saved, or not read back: %v", q.Box, err)
	}
	if _, listed := x.s.State.ListedBox(q.Box); !listed && code == "box_unavailable" {
		code, again = "not_found", false // no box that could come back
	}
	x.refuseSend(id, code, again)
}

// sendNotResumed answers a message whose resume was refused as agent.resume
// is answered. The app sends it again by itself only where that can help.
func (s *Server) sendNotResumed(q boxes.Send, err error) map[string]any {
	out := s.resumed(boxes.AgentResume{Box: q.Box, Agent: q.Agent}, "", err)
	if _, ok := errors.AsType[boxes.LoggedOut](err); ok {
		return out // which only the user can change
	}
	if _, ok := errors.AsType[boxes.NeedsRestart](err); ok {
		return out // likewise
	}
	detail, _ := out["detail"].(map[string]string)
	if code := out["code"]; code == "outcome_unknown" ||
		code == "box_unavailable" && (detail["reason"] == "recovering" || detail["reason"] == "starting") {
		out["retry"] = true
	}
	return out
}

// cancelBoxSend answers a send.cancel.
func (x *connection) cancelBoxSend(id, rid string) {
	s, err := x.s.Boxes.Cancel(x.ctx, x.device, rid)
	switch {
	case err == nil:
		x.reply(id, sendState(s), 0)
	case errors.Is(err, boxes.ErrNoSend):
		x.err(id, "not_found")
	case errors.Is(err, boxes.ErrTooLate):
		x.err(id, "too_late")
	default:
		log.Printf("a message not taken back: %v", err)
		x.err(id, "internal")
	}
}

// queryBoxSend answers one rid of a send.query.
func (x *connection) queryBoxSend(id, rid string) error {
	s, ok, err := boxes.ReadSend(x.ctx, x.s.Store, x.device, rid)
	if err != nil {
		return err
	}
	if !ok {
		s = boxes.SendState{RID: rid, State: "none", At: time.Now().UnixMilli()}
	}
	x.reply(id, sendState(s), 0)
	return nil
}

// boxSince is resume.boxSends, nil if the app doesn't ask for them. It isn't ok
// outside the range of a version.
func boxSince(req map[string]json.RawMessage) (since *int64, ok bool) {
	raw, named := req["boxSends"]
	if !named {
		return nil, true
	}
	var r struct{ Since *int64 }
	if json.Unmarshal(raw, &r) != nil || r.Since == nil || *r.Since < 0 || *r.Since > maxVersion {
		return nil, false
	}
	return r.Since, true
}

// catchupBoxSends pushes the box messages that changed. They go in the order of
// their versions, and after the conversation's updates that wait to be sent.
func (x *connection) catchupBoxSends() {
	if x.boxSends == nil {
		return
	}
	all, err := boxes.SendsSince(x.ctx, x.s.Store, x.device, *x.boxSends, 100)
	if err != nil {
		return // no box was ever made, or the next look finds them
	}
	for _, s := range all {
		// A time to come says that the clock was set back, not how long to wait.
		if age := time.Since(time.UnixMilli(s.At)); s.Started() && 0 <= age && age < startedAfter {
			return
		}
		x.out.push(sendState(s), 2)
		*x.boxSends = s.Version
	}
}
