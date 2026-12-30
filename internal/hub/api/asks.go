package api

import (
	"encoding/json"
	"log"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/state"
)

func (x *connection) ask(id string, req map[string]json.RawMessage) {
	if !x.limit(false) {
		x.err(id, "rate_limited")
		return
	}
	box, dialog := get[string](req, "box"), get[string](req, "dialog")
	if box == "" || get[string](req, "m") != "" || get[string](req, "term") != "" {
		x.err(id, "not_found")
		return
	}
	parts, found, err := boxes.ReadQuestion(x.ctx, x.s.Store, box, get[string](req, "agent"), dialog)
	if err != nil {
		log.Printf("box %s: question not read: %v", box, err)
	}
	if !found || err != nil {
		x.err(id, "not_found")
		return
	}
	x.reply(id, struct {
		T string `json:"t"`
		state.AskDetail
	}{"ask.detail", state.DetailOf(dialog, agentwire.AskOpen{Input: json.RawMessage(`{}`), Questions: parts})}, 0)
}
