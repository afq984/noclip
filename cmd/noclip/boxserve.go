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
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
)

// hubBoxes turns boxes on at startup, or when the user creates the first box.
type hubBoxes struct {
	db      *store.Store
	off     error // why startup keeps boxes off
	mu      sync.Mutex
	manager *boxes.Manager // nil while boxes are off
	closed  bool
	tell    func(hub.Box) // told of each box that changes
}

var errBoxRecords = errors.New("the hub can't set up its box records")

// on locks, installs and attaches, once. A failure leaves boxes off.
func (h *hubBoxes) on() (*boxes.Manager, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.closed:
		return nil, errors.New("the hub is shutting down")
	case h.off != nil || h.manager != nil:
		return h.manager, h.off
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
	m.OnChange(h.tell)
	h.manager = m
	return m, nil
}

// ready turns boxes on if they aren't, and returns what a box call needs. A
// failure leaves the next call to try again.
func (h *hubBoxes) ready(serving hubServing) (*boxes.Manager, boxes.Setup, error) {
	var setup boxes.Setup
	m, err := h.on()
	if err == nil {
		setup, err = serving.boxSetup()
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

// create runs the app's box.create. The first box on this host turns boxes on.
func (h *hubBoxes) create(serving hubServing) func(context.Context, boxes.CreateRequest) (boxes.Creation, error) {
	return func(ctx context.Context, q boxes.CreateRequest) (boxes.Creation, error) {
		m, setup, err := h.ready(serving)
		if err != nil {
			return boxes.Creation{}, err
		}
		return m.Create(ctx, q, setup)
	}
}

// power runs the app's box.start and box.stop.
func (h *hubBoxes) power(serving hubServing) func(context.Context, string, bool) error {
	return func(ctx context.Context, id string, on bool) error {
		m, setup, err := h.ready(serving)
		if err != nil {
			return err
		}
		return m.SetRunning(ctx, id, setup, on)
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

// supervise keeps the recorded boxes open from now on. Without boxes it does
// nothing.
func (h *hubBoxes) supervise(ctx context.Context, serving hubServing) {
	if h.manager == nil {
		return
	}
	setup, err := serving.boxSetup()
	if err == nil {
		err = h.manager.Supervise(ctx, setup)
	}
	if err != nil {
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

// tellBox puts a box, and then its agents as the records have them, in the
// app's list.
func tellBox(db *store.Store, registry *state.Registry) func(hub.Box) {
	logged := map[string]string{} // by box, the damaged records already named
	return func(b hub.Box) {
		registry.Box(b)
		agents, bad, err := boxes.Agents(context.Background(), db, b.Box, registry.Get)
		if said := fmt.Sprint(bad); bad != nil && logged[b.Box] != said {
			logged[b.Box] = said
			fmt.Fprintf(os.Stderr, "noclip: box %s: some records can't be read: %s\n", b.Box, said)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "noclip: box %s: its agents can't be listed: %v\n", b.Box, err)
			return
		}
		registry.BoxAgents(b.Box, agents)
	}
}

// showBoxes puts the recorded boxes in the app's list, and says why boxes are off.
func showBoxes(ctx context.Context, db *store.Store, registry *state.Registry, off error) *api.Boxes {
	all, err := boxes.Listed(ctx, db)
	if err != nil {
		fmt.Fprintln(os.Stderr, "noclip: boxes can't be listed:", err)
		off = cmp.Or(off, errors.New("the hub can't read its box records; its log says why"))
	}
	tell := tellBox(db, registry)
	for _, b := range all {
		tell(b)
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
	used = slices.ContainsFunc([]string{xdg("XDG_CONFIG_HOME", ".config") + "/noclip/boxes", h.State + "/boxes"}, func(dir string) bool {
		_, err := os.Lstat(dir)
		return err == nil
	})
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
	if !h.Headless && !strings.HasPrefix(h.Cfg.Listen, "unix:") {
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
