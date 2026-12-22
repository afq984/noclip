package api

import (
	"cmp"
	"context"
	"encoding/json"
	"log"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/state"
)

// Boxes is what a hub with box support tells the app. A nil one has none.
type Boxes struct {
	Off string // why boxes are off on this hub, empty when they aren't
}

// Agents in boxes aren't served yet, so no harness offers to start one.
var boxHarnesses = []map[string]any{{"kind": "claude", "name": "Claude Code", "agents": false}, {"kind": "codex", "name": "Codex", "agents": false}}

// welcomeBoxes adds what a version 3 app is told about boxes. Box records that
// can't be read turn boxes off for it, and nothing else.
func (s *Server) welcomeBoxes(ctx context.Context, device string, welcome map[string]any) {
	why := s.Boxes.Off
	version, err := boxes.SendVersion(ctx, s.Store, device)
	if err != nil {
		log.Printf("box messages can't be read: %v", err)
		why = cmp.Or(why, "the hub can't read its box messages; its log says why")
	}
	told := map[string]any{"harnesses": boxHarnesses, "sendVersion": version}
	welcome["boxes"] = told
	if why != "" {
		told["off"] = fitOff(why, func(off string) bool {
			told["off"] = off
			data, _ := json.Marshal(welcome)
			return len(data) <= 1<<10 // api.md §2.8
		})
	}
}

// fitOff cuts why boxes are off until it fits, after a whole path if it can,
// and says that there is more.
func fitOff(why string, fits func(string) bool) string {
	if fits(why) {
		return why
	}
	for i := strings.LastIndex(why, ", "); i > 0; i = strings.LastIndex(why[:i], ", ") {
		if cut := why[:i] + ", and more"; fits(cut) {
			return cut
		}
	}
	r := []rune(why)
	for r = r[:min(len(r), 1<<10)]; len(r) > 0 && !fits(string(r)+"… and more"); {
		r = r[:len(r)-1]
	}
	return string(r) + "… and more"
}

// pushState sends one registry message in the form the connection's app knows.
// Version 2 predates boxes: delete its two branches with it.
func (x *connection) pushState(v any) {
	switch d := v.(type) {
	case state.Delta:
		x.epoch, x.av = d.Epoch, d.V
		if x.proto != 2 || d.BoxUpsert == nil {
			x.out.push(d, 1)
		}
	case state.Snapshot:
		x.epoch, x.av = d.Epoch, d.V
		if x.proto == 2 {
			d.Boxes = nil
		}
		x.out.push(d, 1)
	}
}
