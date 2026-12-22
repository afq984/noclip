package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
)

// startupBoxes is the hub's check before it serves. used means a box may exist
// on this host, and off is why boxes stay off. It fails only when a box's
// mounts reach a protected path and a box may be running. It changes nothing,
// and never stops or starts a box.
func startupBoxes(ctx context.Context, h hubServing) (used bool, off, err error) {
	// Only box use makes these folders. `noclip setup` makes neither.
	if used = slices.ContainsFunc([]string{xdg("XDG_CONFIG_HOME", ".config") + "/noclip/boxes", h.State + "/boxes"}, func(dir string) bool {
		_, err := os.Lstat(dir)
		return err == nil
	}); !used {
		return false, nil, nil
	}
	h.Cwd, _ = os.Getwd() // the paths below need both, and say so
	h.Exe, _ = os.Executable()
	var tcp error
	if !h.Headless && !strings.HasPrefix(h.Cfg.Listen, "unix:") {
		_, _, tcp = h.boxPaths()
		h.Cfg.Listen = "unix:" + h.Admin // the other paths still count
	}
	// If the paths can't be computed, boxes are off and nothing is compared.
	state, protect, err := h.boxPaths()
	if err == nil {
		data := xdg("XDG_DATA_HOME", ".local/share") + "/noclip"
		var reached []string
		reached, err = launch.Reached(launch.Config{Home: os.Getenv("HOME"), Data: data, Programs: data + "/box-programs", State: state}, protect)
		if len(reached) > 0 {
			err = errors.Join(fmt.Errorf("boxes can reach %s", strings.Join(reached, ", ")), err)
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
