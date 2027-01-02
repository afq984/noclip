package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/api"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/folder"
	"github.com/afq984/noclip/internal/hub/history"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/transcript"
)

// hubBoxes turns boxes on at startup, or when the user creates the first box.
type hubBoxes struct {
	db         *store.Store
	drain      func()
	off        error              // why startup keeps boxes off
	hostAgents bool               // the user turned the host on
	files      *boxes.Attachments // what messages to agents may carry
	programs   func() error       // hubPrograms
	mu         sync.Mutex
	records    sync.Map       // [box, run] -> pending, found or missing
	manager    *boxes.Manager // nil while boxes are off
	closed     bool
	runKey     []byte           // set before serving
	tell       func(hub.Box)    // told of each box that changes
	read       func(box string) // puts a box's agents in the app's list again
	shown      func(box string) []hub.Agent
	// doing is told what a box's agent does, by its own output. It must not wait.
	doing func(box, agent, run, step, reply string, done bool)
	// recalled is told what an agent did last before this hub, when, and when it
	// asked what is open.
	recalled func(box, agent, run, step, reply string, at int64, asked map[string]int64)
	// elsewhere is told of another program in a host agent's session. It must not wait.
	elsewhere func(box, agent, run string, now *hub.BoxElsewhere)
	// left is told what a host agent's ended runs left running. It must not wait.
	left func(box, agent string, now *hub.LeftRunning)
}

var errBoxRecords = errors.New("the hub can't set up its box records")

// on locks, installs and attaches, once. A failure leaves boxes off.
func (h *hubBoxes) on() (*boxes.Manager, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.closed:
		return nil, errors.New("the hub is shutting down")
	case h.manager != nil:
		return h.manager, nil
	case h.off != nil && !h.hostAgents:
		return nil, h.off
	}
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	m, err := boxes.LockRuntime(runtime)
	if err != nil {
		return nil, fmt.Errorf("XDG_RUNTIME_DIR %q must be your own 0700 folder, with no symlink or mount in the way, serving one hub: %w", runtime, err)
	}
	if err = h.db.InstallBoxes(); err == nil {
		err = m.Attach(h.db)
	}
	if err != nil {
		m.Close()
		return nil, fmt.Errorf("%w: %w", errBoxRecords, err)
	}
	m.OnChange(func(b hub.Box) {
		if h.hostAgents || b.Box != launch.HostID { // off, the app doesn't mention it
			h.tell(b)
		}
	})
	events := boxes.AgentEvents{Changed: later(h.read), Left: h.left}
	if tell := h.elsewhere; tell != nil {
		events.Elsewhere = func(a boxes.AgentRun, now *hub.BoxElsewhere) { tell(a.Box, a.Agent, a.Run, now) }
	}
	if tell := h.doing; tell != nil {
		events.Activity = func(a boxes.AgentRun, what adapter.Activity) {
			tell(a.Box, a.Agent, a.Run, what.Step, what.Reply, what.Done)
		}
	}
	if tell := h.recalled; tell != nil {
		events.Recalled = func(a boxes.AgentRun, what adapter.Activity, at int64, asked map[string]int64) {
			tell(a.Box, a.Agent, a.Run, what.Step, what.Reply, at, asked)
		}
	}
	m.OnAgents(events)
	if h.files != nil {
		m.TakeFiles(*h.files)
	}
	m.TakePrograms(h.programs)
	h.manager = m
	return m, nil
}

// setups is the setup for what is turned on: the boxes', with the host's in it
// if the user turned the host on. The error is why there is none for boxes. The
// host has none of the boxes' checks, so it is there whatever keeps them off.
func (h *hubBoxes) setups(serving hubServing) (boxes.Setup, error) {
	var setup boxes.Setup
	err := h.off
	if err == nil {
		setup, err = serving.boxSetup()
		setup.Drain = h.drain
		setup.RunKey, setup.Shown = h.runKey, h.shown
	}
	if !h.hostAgents {
		return setup, err
	}
	host, bad := serving.hostSetup()
	if bad != nil {
		fmt.Fprintln(os.Stderr, "noclip: host agents are off:", bad)
		return setup, err
	}
	if err != nil {
		setup = boxes.Setup{RuntimeDir: host.RuntimeDir, NoBoxes: true}
	}
	host.RunKey, host.Shown = h.runKey, h.shown
	setup.Host = &host
	return setup, err
}

// ready turns boxes on if they aren't, and returns what a call about box id
// needs; a creation has no ID yet. A failure leaves the next call to try again.
func (h *hubBoxes) ready(serving hubServing, id string) (*boxes.Manager, boxes.Setup, error) {
	var setup boxes.Setup
	m, err := h.on()
	if err == nil {
		setup, err = h.setups(serving)
		if id == launch.HostID && setup.Host != nil {
			err = nil
		}
	}
	if err != nil {
		why := err.Error()
		if errors.Is(err, errBoxRecords) {
			why = errBoxRecords.Error() // database text stays in the log
		}
		err = fmt.Errorf("%w: %w", api.NotSetUp(why), err)
	}
	return m, setup, err
}

// usable reports whether the host can be offered.
func (h *hubBoxes) usable() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hostAgents && h.manager != nil
}

// create runs the app's box.create. The first box on this host turns boxes on.
func (h *hubBoxes) create(serving hubServing) func(context.Context, boxes.CreateRequest) (boxes.Creation, error) {
	return func(ctx context.Context, q boxes.CreateRequest) (boxes.Creation, error) {
		m, setup, err := h.ready(serving, "")
		if err != nil {
			return boxes.Creation{}, err
		}
		return m.Create(ctx, q, setup)
	}
}

// power runs the app's box.start and box.stop.
func (h *hubBoxes) power(serving hubServing) func(context.Context, string, bool) error {
	return func(ctx context.Context, id string, on bool) error {
		m, setup, err := h.ready(serving, id)
		if err != nil {
			return err
		}
		return m.SetRunning(ctx, id, setup, on)
	}
}

// bind runs the app's box.bindMounts.add, which without a box only checks.
func (h *hubBoxes) bind(serving hubServing, picker *boxes.FolderBrowser) func(context.Context, string, string, bool) (boxes.BindFolder, error) {
	return func(ctx context.Context, id, folder string, write bool) (boxes.BindFolder, error) {
		m, setup, err := h.ready(serving, id)
		if err != nil {
			return boxes.BindFolder{}, err
		}
		if id == "" {
			return picker.CheckBind(ctx, setup.BindRules(), folder)
		}
		return m.AddBindMount(ctx, setup, picker, id, folder, write)
	}
}

// unbind runs the app's box.bindMounts.remove.
func (h *hubBoxes) unbind(serving hubServing) func(context.Context, string, string) error {
	return func(ctx context.Context, id, path string) error {
		m, setup, err := h.ready(serving, id)
		if err != nil {
			return err
		}
		return m.RemoveBindMount(ctx, setup, id, path)
	}
}

// setHarness runs the app's box.harnesses.add and box.harnesses.remove. One that isn't installed would
// keep the box from starting.
func (h *hubBoxes) setHarness(serving hubServing) func(context.Context, string, string, bool) error {
	return func(ctx context.Context, id, name string, on bool) error {
		m, setup, err := h.ready(serving, id)
		if err != nil {
			return err
		}
		home := setup.Home
		setup.CheckHarness = func(name string) error {
			if err := launch.CheckHarness(home, name); err != nil {
				return unready(err)
			}
			return nil
		}
		return m.SetHarness(ctx, setup, id, name, on)
	}
}

// copyLogin runs the app's box.copyLogin, with the logins of the hub's home.
func (h *hubBoxes) copyLogin(serving hubServing) func(context.Context, string, string, []string) (map[string]string, error) {
	return func(ctx context.Context, device, id string, names []string) (map[string]string, error) {
		m, setup, err := h.ready(serving, id)
		if err != nil {
			return nil, err
		}
		return m.CopyLogins(ctx, setup, id, names)
	}
}

// start runs the app's agent.start.
func (h *hubBoxes) start(serving hubServing) func(context.Context, boxes.AgentStart) (boxes.StartedAgent, error) {
	return func(ctx context.Context, q boxes.AgentStart) (boxes.StartedAgent, error) {
		m, setup, err := h.ready(serving, q.Box)
		if err != nil && q.Box != launch.HostID && h.off != nil {
			// As with no host: boxes that are off look nothing up.
			return boxes.StartedAgent{}, api.BoxesOff(h.off.Error())
		}
		if err != nil { // an earlier request with this key may have saved its agent
			return boxes.StartedAgent{}, fmt.Errorf("%w: %w", boxes.ErrUnknown, err)
		}
		made, err := m.StartAgent(ctx, setup, q)
		h.read(q.Box) // a start with no process may have settled with nothing else to tell of it
		return made, err
	}
}

// mark marks one of the hub's own pages of a past or subagent conversation.
func (h *hubBoxes) mark(ctx context.Context, f history.File) (func([]transcript.Event) []transcript.Event, func()) {
	h.mu.Lock()
	m := h.manager
	h.mu.Unlock()
	if m == nil {
		return func(events []transcript.Event) []transcript.Event { return events }, func() {}
	}
	return m.MarkFile(ctx, f)
}

// fileOut uses only the existing manager, even when Host is off.
func (h *hubBoxes) fileOut(ctx context.Context, id string, q boxes.FileRequest) boxes.FileResult {
	h.mu.Lock()
	m := h.manager
	off := h.off != nil || h.closed
	h.mu.Unlock()
	if m == nil || off {
		var result boxes.FileResult
		result.File.Error = "box_offline"
		if h.off != nil {
			result.File.Reason = api.NotSetUp(h.off.Error()).Error()
		}
		return result
	}
	return m.ReadFile(ctx, id, q)
}

// listFolder is fileOut's way, for a folder of a box.
func (h *hubBoxes) listFolder(ctx context.Context, id string, q folder.Query) (folder.Page, error) {
	h.mu.Lock()
	m := h.manager
	off := h.off != nil || h.closed
	h.mu.Unlock()
	if m == nil || off {
		return folder.Page{}, boxes.ErrNotOpen
	}
	return m.ListFolder(ctx, id, q)
}

// picture reads a picture of a host agent's conversation for the app.
func (h *hubBoxes) picture(ctx context.Context, at transcript.ImageAt) ([]byte, string, error) {
	h.mu.Lock()
	m := h.manager
	h.mu.Unlock()
	if m == nil {
		return nil, "", errors.New("boxes are off")
	}
	return m.SessionPicture(ctx, at)
}

// converse opens a box agent's conversation for the app. It turns nothing on: an
// agent in the list means that boxes already are.
func (h *hubBoxes) converse(box, agent string) (api.Conversation, error) {
	h.mu.Lock()
	m := h.manager
	h.mu.Unlock()
	if m == nil {
		return nil, errors.New("boxes are off")
	}
	r, err := m.Converse(box, agent)
	if err != nil {
		return nil, err // and not a nil reader in a Conversation that isn't nil
	}
	return r, nil
}

// conversePast opens what an agent left behind at a /clear, the same way.
func (h *hubBoxes) conversePast(box, agent, session string) (api.Conversation, error) {
	h.mu.Lock()
	m := h.manager
	h.mu.Unlock()
	if m == nil {
		return nil, errors.New("boxes are off")
	}
	r, err := m.ConversePast(box, agent, session)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// send runs the app's box.send. It turns nothing on: whoever has an agent to
// write to has had boxes.
func (h *hubBoxes) send(ctx context.Context, q boxes.Send, text, perAgent int) (boxes.SendState, error) {
	h.mu.Lock()
	m := h.manager
	h.mu.Unlock()
	if m == nil {
		return boxes.SendState{}, boxes.ErrNotOpen
	}
	return m.Send(ctx, q, text, perAgent)
}

// cancel runs the app's send.cancel of such a message.
func (h *hubBoxes) cancel(ctx context.Context, device, rid string) (boxes.SendState, error) {
	h.mu.Lock()
	m := h.manager
	h.mu.Unlock()
	if m == nil {
		return boxes.SendState{}, boxes.ErrNoSend
	}
	return m.Cancel(ctx, device, rid)
}

// models runs the app's agent.models. It turns nothing on, as send doesn't.
func (h *hubBoxes) models(ctx context.Context, box, agent string) (boxes.AgentModels, error) {
	h.mu.Lock()
	m := h.manager
	h.mu.Unlock()
	if m == nil {
		return boxes.AgentModels{}, boxes.ErrNotOpen
	}
	return m.AgentModels(ctx, box, agent)
}

// askModels runs the app's models.ask. It turns nothing on, either.
func (h *hubBoxes) askModels(harness string) error {
	h.mu.Lock()
	m := h.manager
	h.mu.Unlock()
	if m == nil {
		return boxes.ErrNotOpen
	}
	return m.AskModels(os.Getenv("HOME"), harness)
}

// commands runs the app's agent.commands. It turns nothing on, either.
func (h *hubBoxes) commands(ctx context.Context, box, agent string) ([]adapter.SlashCommand, error) {
	h.mu.Lock()
	m := h.manager
	h.mu.Unlock()
	if m == nil {
		return nil, boxes.ErrNotOpen
	}
	return m.AgentCommands(ctx, box, agent)
}

// configure runs the app's agent.configure. It turns nothing on, either.
func (h *hubBoxes) configure(ctx context.Context, q boxes.AgentChoice) (boxes.AgentModels, error) {
	h.mu.Lock()
	m := h.manager
	h.mu.Unlock()
	if m == nil {
		return boxes.AgentModels{}, boxes.ErrNotOpen
	}
	return m.ConfigureAgent(ctx, q)
}

// rename runs the app's agent.rename. It turns nothing on, either.
func (h *hubBoxes) rename(ctx context.Context, box, agent, name string) error {
	h.mu.Lock()
	m := h.manager
	h.mu.Unlock()
	if m == nil {
		return boxes.ErrNotOpen
	}
	return m.Rename(ctx, box, agent, name, boxes.ByUser)
}

// remove runs the app's agent.remove. It turns nothing on, either.
func (h *hubBoxes) remove(ctx context.Context, box, agent, run string, removed bool) error {
	h.mu.Lock()
	m := h.manager
	h.mu.Unlock()
	if m == nil {
		return boxes.ErrNotOpen
	}
	return m.SetRemoved(ctx, box, agent, run, removed)
}

// readPause is between two readings of one box. Each sends the app what has
// changed, and an agent can change its name as fast as it can ask: the pause is
// as long as the app's list waits to be told anyway.
const readPause = 100 * time.Millisecond

// later reads a box's agents on a goroutine of its own, once for all that is
// asked of the box meanwhile: the hub's live loop must not wait.
func later(read func(box string)) func(boxes.AgentRun) {
	var mu sync.Mutex
	again := map[string]bool{} // boxes with a reader, and whether to read once more
	return func(a boxes.AgentRun) {
		mu.Lock()
		defer mu.Unlock()
		_, busy := again[a.Box]
		again[a.Box] = true
		if busy {
			return
		}
		go func() {
			mu.Lock()
			defer mu.Unlock()
			for again[a.Box] {
				again[a.Box] = false
				mu.Unlock()
				read(a.Box)
				time.Sleep(readPause)
				mu.Lock()
			}
			delete(again, a.Box)
		}()
	}
}

// reachable says whether a box's mounts would reach a protected path, or why
// that can't be told.
func reachable(state string, protect []string) (bool, error) {
	data := xdg("XDG_DATA_HOME", ".local/share") + "/noclip"
	reached, err := launch.Reached(launch.Config{Home: os.Getenv("HOME"), Data: data, Programs: data + "/box-programs", State: state}, protect)
	if len(reached) > 0 {
		return true, errors.Join(fmt.Errorf("boxes can reach %s", strings.Join(reached, ", ")), err)
	}
	return false, err
}

// stop runs the app's agent.stop.
func (h *hubBoxes) stop(serving hubServing) func(context.Context, boxes.AgentStop) error {
	return func(ctx context.Context, q boxes.AgentStop) error {
		m, _, err := h.ready(serving, q.Box)
		if err != nil && q.Box != launch.HostID && h.off != nil {
			return api.BoxesOff(h.off.Error())
		}
		if err != nil { // an earlier request with this key may have saved its stop
			return fmt.Errorf("%w: %w", boxes.ErrUnknown, err)
		}
		err = m.StopAgent(ctx, q)
		h.read(q.Box) // the driver reads stopping at once
		return err
	}
}

// endLeft runs the app's agent.endLeft.
func (h *hubBoxes) endLeft(serving hubServing) func(context.Context, string, string, []hub.LeftCommand) error {
	return func(ctx context.Context, box, agent string, which []hub.LeftCommand) error {
		m, _, err := h.ready(serving, box)
		if err != nil {
			return fmt.Errorf("%w: %w", boxes.ErrNotOpen, err)
		}
		return m.EndLeft(ctx, box, agent, which)
	}
}

// resume runs the app's agent.resume.
func (h *hubBoxes) resume(serving hubServing) func(context.Context, boxes.AgentResume) (string, error) {
	return func(ctx context.Context, q boxes.AgentResume) (string, error) {
		m, setup, err := h.ready(serving, q.Box)
		if err != nil && q.Box != launch.HostID && h.off != nil {
			return "", api.BoxesOff(h.off.Error())
		}
		if err != nil { // an earlier request with this key may have saved its run
			return "", fmt.Errorf("%w: %w", boxes.ErrUnknown, err)
		}
		run, err := m.ResumeAgent(ctx, setup, q)
		if errors.Is(err, boxes.Refusal("record_missing")) {
			h.records.Store([2]string{q.Box, q.Run}, "missing")
		}
		h.read(q.Box)
		return run, err
	}
}

// supervise keeps the recorded boxes open from now on. Without boxes it does
// nothing. With the host on, it records it and starts its unit, so that it is
// there to pick; with it off, it leaves a running one alone and says so.
func (h *hubBoxes) supervise(ctx context.Context, serving hubServing) {
	if !h.hostAgents {
		if may, _ := boxes.HostMayRun(ctx, h.db.DB); may {
			fmt.Fprintln(os.Stderr, "noclip: host agents are off, and may still be running; stop them with: systemctl --user stop", launch.UnitName(launch.HostID))
		}
	}
	if h.manager == nil {
		return
	}
	setup, err := h.setups(serving)
	if err != nil && h.off == nil { // startup has said why it keeps boxes off
		fmt.Fprintln(os.Stderr, "noclip: boxes can't be opened:", err)
	}
	// Neither a fault of the host's nor one of the boxes' stops the other.
	if setup.Host == nil && err != nil {
		return
	}
	if setup.Host != nil {
		if err := h.manager.RecordHost(ctx, *setup.Host); err != nil {
			fmt.Fprintln(os.Stderr, "noclip: the host can't be recorded:", err)
			setup.Host = nil
		} else {
			started := setup
			go func() {
				if err := h.manager.SetRunning(context.Background(), launch.HostID, started, true); err != nil {
					fmt.Fprintln(os.Stderr, "noclip: the host didn't start:", err)
				}
			}()
		}
	}
	if err := h.manager.Supervise(ctx, setup); err != nil {
		fmt.Fprintln(os.Stderr, "noclip: boxes can't be opened:", err)
	}
}

// bar refuses box calls from now on and ends the supervisors, before the
// connections close.
func (h *hubBoxes) bar() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	if h.manager != nil {
		h.manager.Bar()
	}
}

// close leaves the store open if a box call is stuck. The process then ends.
func (h *hubBoxes) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	if h.manager == nil || h.manager.Close() {
		h.db.Close()
	}
}

// A box can be offline. Never hold up publication for a session file read.
// Retry inconclusive checks on the next list refresh. Resume checks again.
func (h *hubBoxes) checkRecord(box, agent string, d *hub.Driver) {
	run := d.Run
	key := [2]string{box, run}
	if v, loaded := h.records.LoadOrStore(key, "pending"); loaded {
		d.Resume, d.MissingRecord, d.CheckingResume = v == "found", v == "missing", v == "pending"
		return
	}
	go func() {
		h.mu.Lock()
		m, closed := h.manager, h.closed
		h.mu.Unlock()
		if m == nil || closed {
			h.records.Delete(key)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		found, err := m.HasRecord(ctx, box, agent, run)
		if err != nil {
			h.records.Delete(key)
			return
		}
		status := "missing"
		if found {
			status = "found"
		}
		h.records.Store(key, status)
		h.read(box)
	}()
}

// tellBox is how the app's list is told of a box, with its agents as the records
// have them, and of its agents alone. One reading at a time, so that an older one
// never replaces a newer.
func tellBox(db *store.Store, registry *state.Registry, owner ...*hubBoxes) (box func(hub.Box), agents func(box string)) {
	var turn sync.Mutex
	logged := map[string]string{} // by box, the damaged records already named
	read := func(box string) {
		agents, bad, err := boxes.Agents(context.Background(), db, box, registry.Get)
		if said := fmt.Sprint(bad); bad != nil && logged[box] != said {
			logged[box] = said
			fmt.Fprintf(os.Stderr, "noclip: box %s: some records can't be read: %s\n", box, said)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "noclip: box %s: its agents can't be listed: %v\n", box, err)
			return
		}
		for i, a := range agents {
			if a.Driver == nil || !a.Driver.Ended() || a.Driver.CutOff == "" {
				continue
			}
			d := *a.Driver
			agents[i].Driver = &d
			if !d.Resume && !d.CheckingResume {
				d.MissingRecord = d.State == "stopped"
				continue
			}
			d.Resume, d.CheckingResume = false, true
			if len(owner) > 0 {
				owner[0].checkRecord(box, a.Term, &d)
			}
		}
		registry.BoxAgents(box, agents)
	}
	box = func(b hub.Box) {
		turn.Lock()
		defer turn.Unlock()
		registry.Box(b)
		if b.Phase != "deleting" && b.Phase != "removed" {
			read(b.Box)
		}
	}
	return box, func(id string) {
		turn.Lock()
		defer turn.Unlock()
		read(id)
	}
}

// showBoxes puts the recorded boxes in the app's list, and says why boxes are off.
func showBoxes(ctx context.Context, db *store.Store, registry *state.Registry, off error, host bool) *api.Boxes {
	all, err := boxes.Listed(ctx, db)
	if err != nil {
		fmt.Fprintln(os.Stderr, "noclip: boxes can't be listed:", err)
		off = cmp.Or(off, errors.New("the hub can't read its box records; its log says why"))
	}
	tell, _ := tellBox(db, registry)
	for _, b := range all {
		if host || b.Box != launch.HostID { // off, the app doesn't mention it
			tell(b)
		}
	}
	if errors.Is(off, errBoxRecords) {
		off = errBoxRecords // database text stays in the log
	}
	if off != nil {
		return &api.Boxes{Off: off.Error()}
	}
	return &api.Boxes{}
}

// startupBoxes is the hub's check before it serves. used means a box may exist
// on this host, and off is why boxes stay off. It fails only when a box's
// mounts reach a protected path and a box may be running. It changes nothing,
// and never stops or starts a box.
func startupBoxes(ctx context.Context, h hubServing) (used bool, off, err error) {
	// Only box use makes these folders. `noclip setup` makes neither.
	_, e := os.Lstat(xdg("XDG_CONFIG_HOME", ".config") + "/noclip/boxes")
	used = e == nil
	if journals, e := os.ReadDir(h.State + "/boxes"); !used && !errors.Is(e, os.ErrNotExist) {
		// The host alone is not box use: it keeps nothing from a box.
		used = e != nil || len(journals) == 0 || slices.ContainsFunc(journals, func(d os.DirEntry) bool { return d.Name() != launch.HostID })
	}
	h.Cwd, _ = os.Getwd() // the paths below need both, and say so
	h.Exe, _ = os.Executable()
	if !used { // Nothing to protect yet, but the app is told why no box could run.
		setup, off := h.boxSetup()
		if off == nil {
			_, off = reachable(setup.Settings.State, setup.Settings.Protect)
		}
		return false, off, nil
	}
	var tcp error
	if !strings.HasPrefix(h.Cfg.Listen, "unix:") {
		_, _, tcp = h.boxPaths()
		h.Cfg.Listen = "unix:" + h.Admin // the other paths still count
	}
	// If the paths can't be computed, boxes are off and nothing is compared.
	state, protect, err := h.boxPaths()
	if err == nil {
		var reached bool
		if reached, err = reachable(state, protect); reached {
			// Only now does it matter whether a box is running.
			bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			running, unlisted := activeBoxes(bounded)
			if unlisted != nil {
				unlisted = fmt.Errorf("cannot list box units: %w", unlisted)
				running = []string{"'noclip-box@*'"} // any box may be running
			}
			if len(running) > 0 {
				return true, nil, errors.Join(unlisted, fmt.Errorf("noclip will not serve: %w\nUndo the change, or stop the boxes: systemctl --user stop %s\nThen start noclip again: systemctl --user reset-failed noclip; systemctl --user start noclip", err, strings.Join(running, " ")))
			}
		}
	}
	if off = errors.Join(tcp, err); off != nil {
		fmt.Fprintln(os.Stderr, "noclip: boxes are off:", off)
	}
	return true, off, nil
}

// logRunningBoxes names the box units an earlier run left running, since the app
// can't stop them while boxes are off.
func logRunningBoxes(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	running, err := activeBoxes(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "noclip: cannot list box units:", err)
		running = []string{"'noclip-box@*'"} // any box may be running
	}
	if len(running) > 0 {
		fmt.Fprintln(os.Stderr, "noclip: boxes may still be running, stop them with: systemctl --user stop", strings.Join(running, " "))
	}
}

// activeBoxes lists the box units the user manager has not proved dead.
func activeBoxes(ctx context.Context) (units []string, err error) {
	out, err := setupCommand(ctx, "systemctl", "--user", "list-units", "--all", "--plain", "--no-legend", "--full", "noclip-box@*.service")
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(out) {
		unit, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		id, prefixed := strings.CutPrefix(unit, "noclip-box@")
		id, suffixed := strings.CutSuffix(id, ".service")
		if !prefixed || !suffixed {
			return nil, fmt.Errorf("unexpected systemctl line %q", line)
		}
		if !launch.ValidID(id) {
			continue // the launcher refuses it, so it runs no box
		}
		if invocation, err := boxUnit(ctx, id, "show", "/sys/fs/cgroup"); invocation != "" || err != nil {
			units = append(units, unit)
		}
	}
	return units, nil
}
