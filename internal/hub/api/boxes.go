package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/afq984/noclip/internal/fileview"
	"log"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/folder"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/transcript"
)

// Boxes is what an app is told about boxes, and what it can ask.
type Boxes struct {
	Folders *boxes.FolderBrowser
	// Bind runs box.bindMounts.add, which without a box only checks, and
	// Unbind box.bindMounts.remove. Both are nil where no folder can be chosen.
	Bind   func(ctx context.Context, box, folder string, write bool) (boxes.BindFolder, error)
	Unbind func(ctx context.Context, box, path string) error
	// SetHarness runs box.harnesses.add, and with on false box.harnesses.remove.
	SetHarness func(ctx context.Context, box, harness string, on bool) error
	Off        string // why boxes are off, or ""
	// Create runs box.create, turning boxes on for the first box.
	Create func(context.Context, boxes.CreateRequest) (boxes.Creation, error)
	// Power runs box.start and box.stop.
	Power  func(ctx context.Context, box string, on bool) error
	Delete func(box string, leave bool) error
	// CopyLogin runs box.copyLogin: what came of each harness's login.
	CopyLogin func(ctx context.Context, device, box string, harnesses []string) (map[string]string, error)
	// Start runs agent.start.
	Start func(context.Context, boxes.AgentStart) (boxes.StartedAgent, error)
	// Send runs box.send, with welcome.limits.
	Send func(ctx context.Context, q boxes.Send, text, perAgent int) (boxes.SendState, error)
	// Cancel runs send.cancel of a message that Send took.
	Cancel func(ctx context.Context, device, rid string) (boxes.SendState, error)
	// EndLeft runs agent.endLeft.
	EndLeft func(ctx context.Context, box, agent string, which []hub.LeftCommand) error
	// Stop runs agent.stop.
	Stop func(context.Context, boxes.AgentStop) error
	// Resume runs agent.resume, and returns the new run.
	Resume func(context.Context, boxes.AgentResume) (string, error)
	// Models runs agent.models.
	Models func(ctx context.Context, box, agent string) (boxes.AgentModels, error)
	// AskModels runs models.ask; without it the hub doesn't ask.
	AskModels func(harness string) error
	// Commands runs agent.commands.
	Commands func(ctx context.Context, box, agent string) ([]adapter.SlashCommand, error)
	// Configure runs agent.configure, and returns what the agent uses then.
	Configure func(context.Context, boxes.AgentChoice) (boxes.AgentModels, error)
	// Rename runs agent.rename for the user.
	Rename func(ctx context.Context, box, agent, name string) error
	// Remove runs agent.remove.
	Remove func(ctx context.Context, box, agent, run string, removed bool) error
	// Converse opens a box agent's conversation; without it there is none.
	Converse func(box, agent string) (Conversation, error)
	// ConversePast opens what an agent left behind at a /clear.
	ConversePast func(box, agent, session string) (Conversation, error)
	// Changed puts a box's agents in the app's list again, after a request changed
	// their records.
	Changed func(box string)
	// Attach is what a message to an agent may carry, or nil while they
	// take no files.
	Attach *blob.Limits
	// FileOut reads a file in an already running box.
	FileOut func(context.Context, string, boxes.FileRequest) boxes.FileResult
	// ListFolder lists a folder of an already running box, as the box sees it.
	ListFolder func(context.Context, string, folder.Query) (folder.Page, error)
	// Files reads the host's files for the file view; nil while host agents are off.
	Files func(context.Context, string, *int64) fileview.FileContents
	// Picture reads a picture of a tool's result from a session of a host
	// agent's. It is set with Files.
	Picture func(context.Context, transcript.ImageAt) (data []byte, media string, err error)
}

// NotSetUp is what the hub's host refused, in words the app may show: nothing
// from inside a box, and no secrets.
type NotSetUp string

// Error is the sentence, cut to what a reply should carry. It may name a path.
func (e NotSetUp) Error() string {
	if len(e) <= 512 {
		return string(e)
	}
	return strings.ToValidUTF8(string(e[:512]), "") + "…"
}

// BoxesOff refuses a request about an agent in a box while boxes are off and the app
// hasn't been told, because the host is on. It says why they are.
type BoxesOff string

func (e BoxesOff) Error() string { return NotSetUp(e).Error() }

// boxRequest answers a box request, refusing in the mock's order.
func (x *connection) boxRequest(id, t string, req map[string]json.RawMessage) {
	switch {
	case x.s.Boxes == nil:
		x.err(id, "bad_request")
	case t == "box.delete" && x.s.Boxes.Delete == nil || t == "agent.remove" && x.s.Boxes.Remove == nil ||
		t == "models.ask" && x.s.Boxes.AskModels == nil || t == "agent.discard":
		x.err(id, "not_supported")
	case x.s.Boxes.Off != "":
		x.reply(id, boxError("box_unavailable", "box_unavailable", map[string]string{"reason": "failed"}), 0)
	case t == "box.delete":
		box := get[string](req, "box")
		b, ok := x.s.State.ListedBox(box)
		if !ok || box == launch.HostID || b.Reason == "closed" || b.Phase == "creating" && b.Reason != "incomplete" {
			x.err(id, "not_found")
			return
		}
		go func() { x.reply(id, powered(box, x.s.Boxes.Delete(box, get[bool](req, "leave"))), 0) }()
	case t == "box.copyLogin":
		x.copyLogin(id, get[string](req, "box"), req)
	case t == "box.create":
		x.createBox(id, req)
	case t == "box.bindMounts.add" || t == "box.bindMounts.remove":
		x.bindMounts(id, t == "box.bindMounts.add", req)
	case t == "box.harnesses.add" || t == "box.harnesses.remove":
		x.setHarness(id, get[string](req, "box"), get[string](req, "harness"), t == "box.harnesses.add")
	case t == "box.start" || t == "box.stop":
		x.powerBox(id, get[string](req, "box"), t == "box.start")
	case t == "agent.start":
		x.startAgent(id, req)
	case t == "agent.stop":
		x.stopAgent(id, req)
	case t == "agent.endLeft":
		x.endLeft(id, req)
	case t == "agent.models":
		x.agentModels(id, req)
	case t == "models.ask":
		x.askModels(id, get[string](req, "harness"))
	case t == "agent.commands":
		x.agentCommands(id, req)
	case t == "agent.configure":
		x.configureAgent(id, req)
	case t == "agent.rename":
		x.renameAgent(id, req)
	case t == "agent.remove":
		x.removeAgent(id, req)
	default:
		x.resumeAgent(id, req)
	}
}

// namesBox reports whether a message names a box agent's address anywhere.
func namesBox(req map[string]json.RawMessage) bool {
	type address struct{ M string }
	named := append(get[[]address](req, "items"), get[address](req, "by"), get[address](req, "peer"), address{get[string](req, "m")})
	return slices.ContainsFunc(named, func(a address) bool { return strings.HasPrefix(a.M, "box:") })
}

var boxKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func (x *connection) createBox(id string, req map[string]json.RawMessage) {
	q := boxes.CreateRequest{Device: x.device, Key: get[string](req, "key"), Label: get[string](req, "label")}
	err := json.Unmarshal([]byte(cmp.Or(string(req["harnesses"]), "[]")), &q.Harnesses)
	wire, _ := json.Marshal(q.Label)
	known := boxes.Harnesses()
	if err != nil || !boxKey.MatchString(q.Key) || q.Label == "" || len(wire)-2 > 64 || strings.ContainsFunc(q.Label, unicode.IsControl) ||
		slices.ContainsFunc(q.Harnesses, func(name string) bool { return boxHarnessNamed(known, name) == nil }) {
		x.err(id, "bad_request")
		return
	}
	if raw := req["bindMounts"]; raw != nil {
		if x.s.Boxes.Bind == nil { // never a box without what was asked for
			x.err(id, "not_supported")
			return
		}
		valid := json.Unmarshal(raw, &q.BindMounts) == nil && string(raw) != "null" && utf8.Valid(raw) && len(q.BindMounts) <= 2*launch.MaxBinds
		for i := range q.BindMounts {
			path := q.BindMounts[i].Path
			valid = valid && path != "" && len(path) < 4096 && !strings.ContainsFunc(path, unicode.IsControl)
			q.BindMounts[i].Keys = nil // the hub says which
		}
		if !valid {
			x.err(id, "bad_request")
			return
		}
		q.Folders = x.s.Boxes.Folders
	}
	go func() { // the creation goes on when this connection drops
		made, err := x.s.Boxes.Create(context.Background(), q)
		x.reply(id, created(made, err), 0)
	}()
}

func (x *connection) powerBox(id, box string, on bool) {
	if refusal := x.s.unavailable(box, on); refusal != nil {
		x.reply(id, refusal, 0)
		return
	}
	go func() { // the start or stop goes on when this connection drops
		x.reply(id, powered(box, x.s.Boxes.Power(context.Background(), box, on)), 0)
	}()
}

// copyLogin answers box.copyLogin, which copies logins from the host into a
// running box. Never with the box's or a harness's own words.
func (x *connection) copyLogin(id, box string, req map[string]json.RawMessage) {
	b, listed := x.s.State.ListedBox(box)
	names := get[[]string](req, "harnesses")
	switch {
	case x.s.Boxes.CopyLogin == nil:
		x.err(id, "not_supported")
	case !listed || box == launch.HostID:
		x.reply(id, boxError("not_found", "not_found", nil), 0)
	case len(names) == 0 || len(names) > 8 || len(slices.Compact(slices.Sorted(slices.Values(names)))) != len(names):
		x.err(id, "bad_request")
	case b.Phase != "running":
		x.reply(id, boxError("box_unavailable", "box_unavailable", map[string]string{"reason": "stopped"}), 0)
	default:
		go func() { // the copy goes on when this connection drops
			got, err := x.s.Boxes.CopyLogin(context.Background(), x.device, box, names)
			switch {
			case errors.Is(err, boxes.ErrNoLogin):
				x.err(id, "bad_request")
			case errors.Is(err, boxes.ErrNotOpen):
				x.reply(id, boxError("box_unavailable", "box_unavailable", map[string]string{"reason": "recovering"}), 0)
			case err != nil:
				log.Printf("box %s: logins not copied: %v", box, err)
				x.err(id, "internal")
			default:
				x.reply(id, map[string]any{"t": "ok", "logins": got}, 0)
			}
		}()
	}
}

// setHarness answers box.harnesses.add, after which the box has the harness from its next start on, and
// box.harnesses.remove, which takes that back until then.
func (x *connection) setHarness(id, box, harness string, on bool) {
	b, listed := x.s.State.ListedBox(box)
	switch {
	case x.s.Boxes.SetHarness == nil:
		x.err(id, "not_supported")
	case !listed || box == launch.HostID || b.Reason == "closed" || b.Phase == "creating" || b.Phase == "deleting":
		x.err(id, "not_found")
	case harness == "" || on && CheckNewBoxHarnesses([]string{harness}) != nil:
		x.err(id, "bad_request")
	case !x.limit(true):
		x.err(id, "rate_limited")
	default:
		go func() { // it goes on when this connection drops
			err := x.s.Boxes.SetHarness(context.Background(), box, harness, on)
			x.reply(id, powered(box, err), 0)
		}()
	}
}

// startAgent answers agent.start, refusing in the mock's order.
func (x *connection) startAgent(id string, req map[string]json.RawMessage) {
	q := boxes.AgentStart{Device: x.device, Key: get[string](req, "key"), Box: get[string](req, "box"), Harness: get[string](req, "harness"),
		Folder: get[string](req, "folder"), Mode: get[string](req, "mode"), Model: get[string](req, "model"), Effort: get[string](req, "effort"),
		Name: get[string](req, "name"), AcceptIncompleteScan: get[bool](req, "acceptIncompleteScan")}
	if m := get[struct {
		RID, Text string
		Blocks    json.RawMessage
	}](req, "message"); m.RID != "" || m.Text != "" || m.Blocks != nil {
		q.Message = boxes.StartMessage{RID: m.RID, Text: m.Text, Blocks: string(m.Blocks)}
	}
	// A first message takes no comments: refused, not left out without a word.
	extra := get[map[string]json.RawMessage](req, "message")["comments"] != nil
	given := func(name string) bool { _, ok := req[name]; return ok }
	_, listed := x.s.State.ListedBox(q.Box)
	var kept transcript.Key // the conversation to go on with
	if given("session") {
		var err error
		key := get[string](req, "session")
		if kept, err = transcript.ParseKey(key); err != nil || kept.Subagent != "" || given("folder") || given("message") {
			x.err(id, "bad_request")
			return
		}
		q.Session, q.Conversation = kept.Session, x.s.conversation(key)
	}
	switch {
	case !listed:
		x.reply(id, boxError("not_found", "not_found", nil), 0)
	case given("session") && (q.Box != launch.HostID || kept.Agent != "claude" || q.Harness != "claude"):
		x.err(id, "not_supported") // a box has no conversation noclip didn't start
	case !boxKey.MatchString(q.Key) || q.Harness == "" || given("folder") && !boxes.ValidFolder(q.Folder) || given("model") && !agentwire.ValidModel(q.Model) || given("effort") && !agentwire.ValidModel(q.Effort) ||
		given("name") && !agentwire.ValidName(q.Name) || given("message") && (extra || !q.Message.Valid(x.s.Limits.TextBytes)):
		x.err(id, "bad_request")
	case given("mode") && q.Mode == "": // an empty one here would mean the default
		x.err(id, "not_supported")
	default:
		go func() { // the start goes on when this connection drops
			made, err := x.s.Boxes.Start(context.Background(), q)
			x.reply(id, x.s.started(q.Box, made, err), 0)
		}()
	}
}

// conversation finds one of this computer's conversations among those History
// lists, by its key: its folder and title, as its file has them.
func (s *Server) conversation(key string) func() (folder, title string, ok bool) {
	return func() (string, string, bool) {
		if s.Files == nil {
			return "", "", false
		}
		for _, f := range s.Files.Sessions() {
			if f.Key == key {
				head, ok := s.Files.Head(f)
				return head.Cwd, head.Title, ok
			}
		}
		return "", "", false
	}
}

// stopAgent answers agent.stop. Errors are logged, not sent.
func (x *connection) stopAgent(id string, req map[string]json.RawMessage) {
	at := get[hub.BoxRef](req, "box")
	q := boxes.AgentStop{Device: x.device, Key: get[string](req, "key"), Box: at.Box, Agent: at.Agent, Run: get[string](req, "run")}
	switch _, listed := x.s.State.ListedBox(q.Box); {
	case !listed:
		x.reply(id, boxError("not_found", "not_found", nil), 0)
	case !boxKey.MatchString(q.Key) || q.Run == "":
		x.err(id, "bad_request")
	default:
		go func() { // the stop goes on when this connection drops
			x.reply(id, x.s.stopped(q, x.s.Boxes.Stop(context.Background(), q)), 0)
		}()
	}
}

func (s *Server) stopped(q boxes.AgentStop, err error) map[string]any {
	if err == nil {
		return map[string]any{"t": "ok"}
	}
	return s.refusedAgent("agent.stop", q.Box, q.Agent, err)
}

// endLeft answers agent.endLeft. It says that the commands were signalled, or
// were gone; the agent's list says which are still there.
func (x *connection) endLeft(id string, req map[string]json.RawMessage) {
	at := get[hub.BoxRef](req, "box")
	which := get[[]hub.LeftCommand](req, "commands")
	switch _, listed := x.s.State.ListedBox(at.Box); {
	case !listed:
		x.reply(id, boxError("not_found", "not_found", nil), 0)
	case len(which) == 0 || len(which) > 64 || x.s.Boxes.EndLeft == nil:
		x.err(id, "bad_request")
	default:
		go func() { // the end goes on when this connection drops
			if err := x.s.Boxes.EndLeft(context.Background(), at.Box, at.Agent, which); err != nil {
				x.reply(id, x.s.refusedAgent("agent.endLeft", at.Box, at.Agent, err), 0)
				return
			}
			x.reply(id, map[string]any{"t": "ok"}, 0)
		}()
	}
}

// renameAgent answers agent.rename. The name is the user's from then on; an
// empty one takes it away again.
func (x *connection) renameAgent(id string, req map[string]json.RawMessage) {
	at := get[hub.BoxRef](req, "box")
	name, said := get[any](req, "name").(string)
	switch _, listed := x.s.State.ListedBox(at.Box); {
	case !listed:
		x.reply(id, boxError("not_found", "not_found", nil), 0)
	case !said:
		x.err(id, "bad_request")
	default:
		go func() { // the change goes on when this connection drops
			switch err := x.s.Boxes.Rename(context.Background(), at.Box, at.Agent, name); {
			case err == nil:
				x.reply(id, map[string]any{"t": "ok"}, 0)
			case errors.Is(err, boxes.ErrBadName):
				x.err(id, "bad_request")
			default:
				x.reply(id, x.s.refusedAgent("agent.rename", at.Box, at.Agent, err), 0)
			}
		}()
	}
}

// removeAgent answers agent.remove, which takes an agent from the list or puts it back.
func (x *connection) removeAgent(id string, req map[string]json.RawMessage) {
	at, run := get[hub.BoxRef](req, "box"), get[string](req, "run")
	removed, said := get[any](req, "removed").(bool)
	switch _, listed := x.s.State.ListedBox(at.Box); {
	case !listed:
		x.reply(id, boxError("not_found", "not_found", nil), 0)
	case !said || run == "":
		x.err(id, "bad_request")
	default:
		go func() { // the change goes on when this connection drops
			if err := x.s.Boxes.Remove(context.Background(), at.Box, at.Agent, run, removed); err != nil {
				x.reply(id, x.s.refusedAgent("agent.remove", at.Box, at.Agent, err), 0)
				return
			}
			x.reply(id, map[string]any{"t": "ok"}, 0)
		}()
	}
}

// agentModels answers agent.models.
func (x *connection) agentModels(id string, req map[string]json.RawMessage) {
	at := get[hub.BoxRef](req, "box")
	if _, listed := x.s.State.ListedBox(at.Box); !listed {
		x.reply(id, boxError("not_found", "not_found", nil), 0)
		return
	}
	go func() { // it waits for the agent
		got, err := x.s.Boxes.Models(x.ctx, at.Box, at.Agent)
		if err != nil {
			x.reply(id, x.s.refusedAgent("agent.models", at.Box, at.Agent, err), 0)
			return
		}
		ok := uses(got)
		ok["models"] = boxes.Choices(got.Models)
		x.reply(id, ok, 0)
	}()
}

// askModels answers models.ask once the harness's list is in the boxes' records, which come to the
// app by themselves.
func (x *connection) askModels(id, harness string) {
	go func() { // it waits for the harness
		switch err := x.s.Boxes.AskModels(harness); {
		case err == nil:
			x.reply(id, map[string]any{"t": "ok"}, 0)
		case errors.Is(err, boxes.ErrNoModels):
			x.err(id, "not_supported")
		case errors.Is(err, boxes.ErrNotTold):
			x.err(id, "not_found")
		default:
			log.Printf("the models of a harness can't be asked for: %v", err)
			x.err(id, "internal")
		}
	}()
}

// agentCommands answers agent.commands.
func (x *connection) agentCommands(id string, req map[string]json.RawMessage) {
	at := get[hub.BoxRef](req, "box")
	if _, listed := x.s.State.ListedBox(at.Box); !listed {
		x.reply(id, boxError("not_found", "not_found", nil), 0)
		return
	}
	list, err := x.s.Boxes.Commands(x.ctx, at.Box, at.Agent)
	if err != nil {
		x.reply(id, x.s.refusedAgent("agent.commands", at.Box, at.Agent, err), 0)
		return
	}
	x.reply(id, map[string]any{"t": "ok", "commands": list}, 0)
}

// uses is an answer with what an agent uses now.
func uses(got boxes.AgentModels) map[string]any {
	if got.Next != nil { // what Value stands for
		got.Effort = got.Next.Effort
	}
	ok := map[string]any{"t": "ok"}
	for name, v := range map[string]string{"value": got.Value, "effort": got.Effort} {
		if v != "" {
			ok[name] = v
		}
	}
	return ok
}

// configureAgent answers agent.configure.
func (x *connection) configureAgent(id string, req map[string]json.RawMessage) {
	at := get[hub.BoxRef](req, "box")
	q := boxes.AgentChoice{Device: x.device, Key: get[string](req, "key"), Box: at.Box, Agent: at.Agent, Run: get[string](req, "run"),
		Model: get[string](req, "model"), Effort: get[string](req, "effort")}
	_, model := req["model"]
	_, effort := req["effort"]
	switch _, listed := x.s.State.ListedBox(q.Box); {
	case !listed:
		x.reply(id, boxError("not_found", "not_found", nil), 0)
	case !boxKey.MatchString(q.Key) || q.Run == "" || !model && !effort || model && !agentwire.ValidModel(q.Model) || effort && !agentwire.ValidModel(q.Effort):
		x.err(id, "bad_request")
	default:
		go func() { // the change goes on when this connection drops
			got, err := x.s.Boxes.Configure(context.Background(), q)
			why, refused := errors.AsType[boxes.NotTaken](err)
			switch {
			case err == nil:
				x.reply(id, uses(got), 0)
			case refused:
				x.reply(id, boxError("harness_refused", string(why), nil), 0)
			default:
				x.reply(id, x.s.refusedAgent("agent.configure", q.Box, q.Agent, err), 0)
			}
		}()
	}
}

// folderRefused says why a folder can't be an agent's.
func folderRefused(err error) map[string]any {
	detail := map[string]string{"reason": "folder"}
	if f, ok := errors.AsType[*boxes.FolderError](err); ok {
		for name, v := range map[string]string{"why": f.Why, "folder": f.Folder, "from": f.From, "box": f.Box, "boxFolder": f.BoxFolder, "what": f.What} {
			if v != "" {
				detail[name] = v
			}
		}
	}
	return boxError("bad_request", "bad_request", detail)
}

// refusedAgent is the reply to a request about an agent that didn't go.
func (s *Server) refusedAgent(request, box, agent string, err error) map[string]any {
	if why, ok := errors.AsType[BoxesOff](err); ok {
		return boxError("box_unavailable", why.Error(), map[string]string{"reason": "failed"})
	}
	if state, ok := errors.AsType[boxes.AgentState](err); ok {
		return boxError("agent_state", "agent_state", map[string]string{"reason": string(state)})
	}
	switch {
	case errors.Is(err, boxes.ErrNoAgent):
		return boxError("not_found", "not_found", nil)
	case errors.Is(err, boxes.ErrKeyReused):
		return boxError("rid_conflict", "rid_conflict", nil)
	case errors.Is(err, boxes.ErrNoModels):
		return boxError("not_supported", "not_supported", nil)
	case errors.Is(err, boxes.ErrUnknown):
		log.Printf("box %s: %s: %v", box, request, err)
		return boxError("outcome_unknown", "outcome_unknown", nil)
	}
	log.Printf("box %s: agent %s: %s: %v", box, agent, request, err)
	b, _ := s.State.ListedBox(box)
	status := boxState(b)
	if status == "running" { // and yet it takes no work
		status = "recovering"
	}
	return boxError("box_unavailable", hostSays(err, "box_unavailable"), map[string]string{"reason": status})
}

// resumeAgent answers agent.resume.
func (x *connection) resumeAgent(id string, req map[string]json.RawMessage) {
	at := get[hub.BoxRef](req, "box")
	q := boxes.AgentResume{Device: x.device, Key: get[string](req, "key"), Box: at.Box, Agent: at.Agent, Run: get[string](req, "run"),
		AcceptIncompleteScan: get[bool](req, "acceptIncompleteScan")}
	switch _, listed := x.s.State.ListedBox(q.Box); {
	case !listed:
		x.reply(id, boxError("not_found", "not_found", nil), 0)
	case !boxKey.MatchString(q.Key) || q.Run == "":
		x.err(id, "bad_request")
	default:
		go func() { // the resume goes on when this connection drops
			run, err := x.s.Boxes.Resume(context.Background(), q)
			x.reply(id, x.s.resumed(q, run, err), 0)
		}()
	}
}

func (s *Server) resumed(q boxes.AgentResume, run string, err error) map[string]any {
	if err == nil {
		return map[string]any{"t": "ok", "run": run}
	}
	if why, ok := errors.AsType[boxes.Refusal](err); ok {
		log.Printf("box %s: agent %s not resumed: %v", q.Box, q.Agent, err)
		return boxError(string(why), string(why), nil)
	}
	if errors.Is(err, boxes.ErrFolder) {
		log.Printf("box %s: agent %s not resumed: %v", q.Box, q.Agent, err)
		return folderRefused(err)
	}
	return s.refusedAgent("agent.resume", q.Box, q.Agent, err)
}

// started is the reply to agent.start. Errors are logged, not sent.
func (s *Server) started(box string, made boxes.StartedAgent, err error) map[string]any {
	if why, ok := errors.AsType[BoxesOff](err); ok {
		return boxError("box_unavailable", why.Error(), map[string]string{"reason": "failed"})
	}
	if state, ok := errors.AsType[boxes.AgentState](err); ok { // another agent may have moved to the session
		return boxError("agent_state", "agent_state", map[string]string{"reason": string(state)})
	}
	if taken, ok := errors.AsType[boxes.Taken](err); ok {
		return boxError("session_taken", "session_taken", map[string]string{"box": taken.Box, "agent": taken.Agent})
	}
	if why, ok := errors.AsType[boxes.Refusal](err); ok { // the session is held, or that can't be told
		log.Printf("box %s: no agent started: %v", box, err)
		return boxError(string(why), string(why), nil)
	}
	switch {
	case err == nil:
		return map[string]any{"t": "ok", "box": box, "agent": made.Agent, "run": made.Run}
	case errors.Is(err, boxes.ErrKeyReused):
		return boxError("rid_conflict", "rid_conflict", nil)
	case errors.Is(err, boxes.ErrFolder): // not every one has a reason to show
		log.Printf("box %s: no agent started: %v", box, err)
		return folderRefused(err)
	case errors.Is(err, boxes.ErrNoConversation):
		return boxError("not_found", "not_found", nil)
	case errors.Is(err, boxes.ErrNotOffered):
		return boxError("not_supported", "not_supported", nil)
	case errors.Is(err, boxes.ErrUnknown):
		log.Printf("box %s: agent.start: %v", box, err)
		msg := "outcome_unknown"
		if why, ok := errors.AsType[NotSetUp](err); ok { // boxes couldn't be set up
			msg = why.Error()
		}
		return boxError("outcome_unknown", msg, nil)
	}
	log.Printf("box %s: no agent started: %v", box, err)
	b, _ := s.State.ListedBox(box)
	status := boxState(b)
	if status == "running" { // and yet it takes no work
		status = "recovering"
	}
	return boxError("box_unavailable", hostSays(err, "box_unavailable"), map[string]string{"reason": status})
}

// boxState is the status the app shows for a box (web/shared/box-status.ts).
func boxState(b hub.Box) string {
	switch {
	case b.Router == "restart" || b.Reason == "incompatible":
		return "restart"
	case b.Reason == "" || b.Reason == "check_failed" || b.Reason == "settings_changed":
		if b.Router != "" {
			return "recovering"
		}
		return cmp.Or(map[string]string{"creating": "preparing"}[b.Phase], b.Phase)
	}
	return cmp.Or(map[string]string{"incomplete": "incomplete", "pending_install": "pending", "start_unconfirmed": "starting",
		"stop_unconfirmed": "stopping", "stalled": "recovering", "recovery_failed": "recovering"}[b.Reason], "failed")
}

// unavailable refuses a start or stop of a box as the app sees it now, or nil.
// A Stop goes through for a closed box: it only stops the unit.
func (s *Server) unavailable(id string, on bool) map[string]any {
	b, ok := s.State.ListedBox(id)
	status := ""
	switch {
	case !ok:
		return boxError("not_found", "not_found", nil)
	case b.Reason == "closed" && !on:
		return nil
	case b.Reason == "closed":
		status = "failed"
	case b.Phase == "creating" && b.Reason == "incomplete":
		status = "incomplete"
	case b.Phase == "creating":
		status = "preparing"
	case b.Phase == "deleting":
		status = "deleting"
	default:
		return nil
	}
	return boxError("box_unavailable", "box_unavailable", map[string]string{"reason": status})
}

// hostSays is why the hub's host refused, in words the app may show, or else fallback.
func hostSays(err error, fallback string) string {
	if why, ok := errors.AsType[NotSetUp](err); ok {
		return why.Error()
	}
	if why, ok := errors.AsType[boxes.Moved](err); ok {
		return NotSetUp(why.Error()).Error() // cut like the others
	}
	if why, ok := errors.AsType[boxes.LoggedOut](err); ok {
		return NotSetUp(why.Error()).Error()
	}
	if why, ok := errors.AsType[boxes.NeedsRestart](err); ok {
		return NotSetUp(why.Error()).Error()
	}
	return fallback
}

// powered is the reply to box.start and box.stop. Errors are logged, not sent.
func powered(box string, err error) map[string]any {
	if err == nil {
		return map[string]any{"t": "ok"}
	}
	log.Printf("box %s: %v", box, err)
	code, msg, reason := "box_failed", "box_failed", "setup"
	var f *boxes.Failure
	if errors.As(err, &f) {
		code, msg, reason = f.Code, f.Code, f.Reason
	}
	msg = hostSays(err, msg)
	if code == "outcome_unknown" {
		return boxError(code, msg, nil)
	}
	return boxError(code, msg, map[string]string{"box": box, "reason": reason})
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
	if _, ok := errors.AsType[*boxes.FolderError](err); ok { // a bind mount: no box was made
		return folderRefused(err)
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

func boxHarnessNamed(known []boxes.Harness, kind string) *boxes.Harness {
	for i := range known {
		if known[i].Kind == kind {
			return &known[i]
		}
	}
	return nil
}

// CheckNewBoxHarnesses applies welcome's agent list before copying any
// logins. Run it in Setup.Ready so an old key still finds its box.
func CheckNewBoxHarnesses(names []string) error {
	return checkNewBoxHarnesses(boxes.Harnesses(), names)
}

func checkNewBoxHarnesses(known []boxes.Harness, names []string) error {
	for _, name := range names {
		h := boxHarnessNamed(known, name)
		if h == nil {
			return NotSetUp("unknown box harness")
		}
		if !slices.Contains(h.Places, "box") {
			return NotSetUp("the hub can't start " + h.Name + " in a box")
		}
	}
	return nil
}

// maxWelcome holds all that the hub says of each harness, and still a reason for no boxes.
const maxWelcome = 3 << 10

// welcomeBoxes adds what an app is told about boxes. Box records that
// can't be read turn boxes off for it, and nothing else.
func (s *Server) welcomeBoxes(ctx context.Context, device string, welcome map[string]any) {
	why := s.Boxes.Off
	version, err := boxes.SendVersion(ctx, s.Store, device)
	if err != nil {
		log.Printf("box messages can't be read: %v", err)
		why = cmp.Or(why, "the hub can't read its box messages; its log says why")
	}
	told := map[string]any{"harnesses": boxes.Harnesses(), "sendVersion": version}
	if s.Boxes.Folders != nil {
		told["folders"] = true
		told["browse"] = true
	}
	if s.Boxes.Bind != nil && why == "" {
		told["bindMounts"] = true
	}
	if s.Boxes.Delete != nil && why == "" {
		told["delete"] = true
	}
	if s.Boxes.Remove != nil {
		told["remove"] = true
	}
	if s.Boxes.AskModels != nil {
		told["askModels"] = true
	}
	if s.Boxes.SetHarness != nil && why == "" {
		told["addHarness"] = true
	}
	if s.Boxes.CopyLogin != nil && why == "" {
		told["copyLogin"] = true
	}
	if s.Boxes.Send != nil && s.Boxes.Resume != nil {
		told["sendResumes"] = true
	}
	if s.Boxes.FileOut != nil {
		told["filesOut"] = true
	}
	if s.Boxes.ListFolder != nil && why == "" {
		told["boxFolders"] = true
	}
	if s.Boxes.Attach != nil {
		told["attach"] = s.Boxes.Attach
		if s.reviews() {
			told["changes"], told["boxChanges"] = true, true
		}
	}
	if s.Boxes.Attach != nil || s.Boxes.FileOut != nil {
		told["comments"] = map[string]any{"bytes": boxes.CommentBytes, "count": boxes.CommentCount, "selection": true}
	}
	welcome["boxes"] = told
	if why != "" {
		told["off"] = fitOff(why, func(off string) bool {
			told["off"] = off
			data, _ := json.Marshal(welcome)
			return len(data) <= maxWelcome // api.md §2.8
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
	for r = r[:min(len(r), maxWelcome)]; len(r) > 0 && !fits(string(r)+"… and more"); {
		r = r[:len(r)-1]
	}
	return string(r) + "… and more"
}

// pushState sends one registry message.
func (x *connection) pushState(v any) {
	switch d := v.(type) {
	case state.Delta:
		x.epoch, x.av = d.Epoch, d.V
		x.out.push(d, 1)
	case state.Snapshot:
		x.epoch, x.av = d.Epoch, d.V
		x.unsent = pages(d)
		x.sendPages()
	}
}
