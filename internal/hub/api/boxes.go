package api

import (
	"context"
	"encoding/json"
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

// welcomeBoxes adds what a version 3 app is told about boxes.
func (s *Server) welcomeBoxes(ctx context.Context, device string, welcome map[string]any) error {
	version, err := boxes.SendVersion(ctx, s.Store, device)
	told := map[string]any{"harnesses": boxHarnesses, "sendVersion": version}
	welcome["boxes"] = told
	if s.Boxes.Off != "" {
		told["off"] = fitOff(s.Boxes.Off, func(off string) bool {
			told["off"] = off
			data, _ := json.Marshal(welcome)
			return len(data) <= 1<<10 // api.md §2.8
		})
	}
	return err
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
