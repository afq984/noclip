package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/state"
)

type ApprovalService interface {
	Release(string) error
	Set(context.Context, hub.AgentRef, string, *bool) error
	SetDefault(context.Context, string, bool) error
}

func (x *connection) approvalsUnavailable(id, reason string) {
	x.reply(id, map[string]any{
		"t": "err", "code": "approvals_unavailable",
		"detail": map[string]string{"reason": reason},
	}, 0)
}

func (x *connection) asks(id, operation, m, term string, req map[string]json.RawMessage) {
	if !x.limit(false) {
		x.err(id, "rate_limited")
		return
	}
	dialog := get[string](req, "dialog")
	switch operation {
	case "ask.fetch":
		detail, ok := x.s.State.AskDetail(dialog)
		if raw, boxed := req["box"]; boxed && m == "" && term == "" {
			var box string
			json.Unmarshal(raw, &box)
			parts, found, err := boxes.ReadQuestion(x.ctx, x.s.Store, box, get[string](req, "agent"), dialog)
			if err != nil {
				log.Printf("box %s: question not read: %v", box, err)
			}
			detail, ok = state.DetailOf(dialog, agentwire.AskOpen{Input: json.RawMessage(`{}`), Questions: parts}), found && err == nil
		}
		if !ok {
			x.err(id, "not_found")
			return
		}
		x.reply(id, struct {
			T string `json:"t"`
			state.AskDetail
		}{"ask.detail", detail}, 0)
	case "ask.release":
		if x.s.Approvals == nil || dialog == "" {
			x.err(id, "not_found")
			return
		}
		if err := x.s.Approvals.Release(dialog); err != nil {
			x.err(id, publicError(err))
			return
		}
		x.reply(id, map[string]string{"t": "ok"}, 0)
	case "approvals.set":
		var hold *bool
		if m == "" || term == "" || json.Unmarshal(req["hold"], &hold) != nil {
			x.err(id, "bad_request")
			return
		}
		a, exists, ready := x.s.State.Get(m, term)
		if !exists || !ready || a.Stale {
			x.err(id, "not_found")
			return
		}
		if !a.Capabilities.Hold {
			x.approvalsUnavailable(id, hub.HarnessFor(a.Kind).HoldUnavailable)
			return
		}
		if x.s.Approvals == nil {
			x.err(id, "not_found")
			return
		}
		if err := x.s.Approvals.Set(x.ctx, hub.AgentRef{M: m, Term: term}, x.device, hold); err != nil {
			if errors.Is(err, state.ErrApprovalProcessUnavailable) {
				x.reply(id, map[string]string{"t": "err", "code": err.Error(), "msg": "The hub cannot identify the agent's live process."}, 0)
			} else {
				x.err(id, publicError(err))
			}
			return
		}
		x.reply(id, map[string]string{"t": "ok"}, 0)
	case "approvals.default.set":
		kind := get[string](req, "kind")
		var hold *bool
		if kind == "" || json.Unmarshal(req["hold"], &hold) != nil || hold == nil {
			x.err(id, "bad_request")
			return
		}
		harness := hub.HarnessFor(kind)
		if !harness.Caps.Hold {
			x.approvalsUnavailable(id, harness.HoldUnavailable)
			return
		}
		if x.s.Approvals == nil {
			x.err(id, "not_found")
			return
		}
		if err := x.s.Approvals.SetDefault(x.ctx, kind, *hold); err != nil {
			x.err(id, publicError(err))
			return
		}
		x.reply(id, map[string]string{"t": "ok"}, 0)
	}
}
