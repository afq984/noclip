package api

// What was said in another program that had an agent's session, and the agent
// doesn't know (api.md §2.9, "Another program in the session").

import (
	"encoding/json"
	"errors"
	"log"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// maxElsewhere is how long the words in one elsewhere.words may be, as JSON.
const maxElsewhere = 48 << 10

type elsewhereText struct {
	By   string `json:"by"` // "user" or "agent"
	Text string `json:"text"`
}

func (x *connection) elsewhere(id, operation string, req map[string]json.RawMessage) {
	if !x.limit(false) {
		x.err(id, "rate_limited")
		return
	}
	box, agent, said := get[string](req, "box"), get[string](req, "agent"), get[string](req, "said")
	refuse := func(err error) {
		if errors.Is(err, boxes.ErrNotSaid) {
			x.err(id, "not_found")
			return
		}
		log.Printf("box %s: %s for %s: %v", box, operation, agent, err)
		x.err(id, "internal")
	}
	if operation == "elsewhere.dismiss" {
		if err := boxes.DismissSaid(x.ctx, x.s.Store, box, agent, said); err != nil {
			refuse(err)
			return
		}
		if x.s.Boxes != nil && x.s.Boxes.Changed != nil {
			x.s.Boxes.Changed(box)
		}
		x.reply(id, map[string]string{"t": "ok"}, 0)
		return
	}
	go func() { // it reads a file
		words, err := boxes.ReadSaid(x.ctx, x.s.Store, box, agent, said)
		if err != nil {
			refuse(err)
			return
		}
		fit, cut := fitWords(words)
		x.reply(id, struct {
			T     string          `json:"t"`
			Said  string          `json:"said"`
			Words []elsewhereText `json:"words"`
			Cut   bool            `json:"cut,omitempty"`
		}{"elsewhere.words", said, fit, cut}, 0)
	}()
}

// fitWords leaves out what is too much: the oldest answers first, then the oldest
// of the user's own words, and at last the end of the only one left.
func fitWords(words []claude.Words) (fit []elsewhereText, cut bool) {
	size := func(w elsewhereText) int {
		b, _ := json.Marshal(w)
		return len(b) + 1
	}
	total := 2
	for _, w := range words {
		t := elsewhereText{"user", w.Text}
		if w.Agent {
			t.By = "agent"
		}
		fit, total = append(fit, t), total+size(t)
	}
	for _, by := range []string{"agent", "user"} {
		var kept []elsewhereText
		for i, t := range fit {
			if left := len(kept) + len(fit) - i; t.By == by && total > maxElsewhere && left > 1 {
				total, cut = total-size(t), true
				continue
			}
			kept = append(kept, t)
		}
		fit = kept
	}
	for len(fit) == 1 && size(fit[0])+2 > maxElsewhere {
		text := fit[0].Text
		fit[0].Text, cut = strings.ToValidUTF8(text[:len(text)*9/10], ""), true
	}
	return fit, cut
}
