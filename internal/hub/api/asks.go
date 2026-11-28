package api

import (
	"context"
	"encoding/json"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/state"
)

type ApprovalService interface {
	Release(string) error
	Set(context.Context, hub.AgentRef, string, bool) error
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
		if m == "" || term == "" || json.Unmarshal(req["hold"], &hold) != nil || hold == nil {
			x.err(id, "bad_request")
			return
		}
		a, exists, ready := x.s.State.Get(m, term)
		if !exists || !ready || a.Stale {
			x.err(id, "not_found")
			return
		}
		if !a.Capabilities.Hold {
			x.reply(id, map[string]any{
				"t": "err", "code": "approvals_unavailable",
				"detail": map[string]string{"reason": hub.HarnessFor(a.Kind).HoldUnavailable},
			}, 0)
			return
		}
		if x.s.Approvals == nil {
			x.err(id, "not_found")
			return
		}
		if err := x.s.Approvals.Set(x.ctx, hub.AgentRef{M: m, Term: term}, x.device, *hold); err != nil {
			x.err(id, publicError(err))
			return
		}
		x.reply(id, map[string]string{"t": "ok"}, 0)
	}
}
