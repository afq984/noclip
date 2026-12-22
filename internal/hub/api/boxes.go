package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/state"
)

// Boxes is what a version 3 app is told about boxes, and what it can ask.
type Boxes struct {
	Off string // why boxes are off, or ""
	// Create runs box.create, turning boxes on for the first box.
	Create func(context.Context, boxes.CreateRequest) (boxes.Creation, error)
}

// NotSetUp is why boxes couldn't be turned on, in words the app may show.
type NotSetUp string

func (e NotSetUp) Error() string { return string(e) }

// boxRequest answers a box request, refusing in the mock's order.
func (x *connection) boxRequest(id, t string, req map[string]json.RawMessage) {
	switch {
	case x.proto != 3 || x.s.Boxes == nil:
		x.err(id, "bad_request")
	case t == "box.delete" || t == "agent.discard" || t == "box.send": // box.send has its own answers
		x.err(id, "not_supported")
	case x.s.Boxes.Off != "":
		x.reply(id, boxError("box_unavailable", "box_unavailable", map[string]string{"reason": "failed"}), 0)
	case t == "box.create":
		x.createBox(id, req)
	default: // start and stop, and agents
		x.err(id, "not_supported")
	}
}

var boxKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func (x *connection) createBox(id string, req map[string]json.RawMessage) {
	q := boxes.CreateRequest{Device: x.device, Key: get[string](req, "key"), Label: get[string](req, "label")}
	err := json.Unmarshal([]byte(cmp.Or(string(req["harnesses"]), "[]")), &q.Harnesses)
	wire, _ := json.Marshal(q.Label)
	offered := func(name string) bool {
		return slices.ContainsFunc(boxHarnesses, func(h map[string]any) bool { return h["kind"] == name })
	}
	if err != nil || !boxKey.MatchString(q.Key) || q.Label == "" || len(wire)-2 > 64 || strings.ContainsFunc(q.Label, unicode.IsControl) ||
		slices.ContainsFunc(q.Harnesses, func(name string) bool { return !offered(name) }) {
		x.err(id, "bad_request")
		return
	}
	go func() { // the creation goes on when this connection drops
		made, err := x.s.Boxes.Create(context.Background(), q)
		x.reply(id, created(made, err), 0)
	}()
}

// created is the reply to box.create. Errors are logged, not sent.
func created(made boxes.Creation, err error) map[string]any {
	if errors.Is(err, boxes.ErrKeyReused) {
		return boxError("rid_conflict", "rid_conflict", nil)
	}
	if err == nil {
		ok := map[string]any{"t": "ok", "box": made.ID}
		if len(made.Missing) > 0 {
			ok["noLogin"] = made.Missing
		}
		return ok
	}
	log.Printf("%s not created: %v", strings.TrimSpace("box "+made.ID), err)
	msg, detail := "box_failed", map[string]string{"reason": cmp.Or(made.Failure(), "setup")}
	if why, ok := errors.AsType[NotSetUp](err); ok {
		msg = why.Error()
	}
	if login, ok := errors.AsType[*os.PathError](err); ok && login.Op == "copy" { // creds names the login file
		detail["file"] = login.Path
	}
	if made.ID != "" {
		detail["box"] = made.ID
	}
	return boxError("box_failed", msg, detail)
}

func boxError(code, msg string, detail map[string]string) map[string]any {
	out := map[string]any{"t": "err", "code": code, "msg": msg}
	if detail != nil {
		out["detail"] = detail
	}
	return out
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
