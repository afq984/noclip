package main

import (
	"errors"
	"path/filepath"

	"github.com/afq984/noclip/internal/box/launch"
)

// hostStage is the launcher's second stage: `noclip host start` replaces itself
// with `noclip host-launch` (launch.HostReexec).
const hostStage = "host-launch"

// hostConfig uses only the environment's home and XDG folders and the host's
// settings file, never the hub's state or a box's settings.
func hostConfig(getenv func(string) string) (launch.HostConfig, error) {
	home := getenv("HOME")
	xdg := func(key, fallback string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return filepath.Join(home, fallback)
	}
	runtime := getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		return launch.HostConfig{}, errors.New("XDG_RUNTIME_DIR is not set")
	}
	s, err := launch.ReadHostSettings(xdg("XDG_CONFIG_HOME", ".config"))
	if err != nil {
		return launch.HostConfig{}, err
	}
	return launch.HostConfig{Home: home, Runtime: runtime, Data: filepath.Join(xdg("XDG_DATA_HOME", ".local/share"), "noclip"),
		State: s.State, Program: s.Program}, nil
}
