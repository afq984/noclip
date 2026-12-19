package main

import (
	"errors"
	"path/filepath"

	"github.com/afq984/noclip/internal/box/launch"
)

// boxStage is the launcher's inner stage: `noclip box`'s namespace step
// (launch.Private) runs `noclip box-launch start ID`. It is internal. Run
// directly, it skips the step, and Exec's check still refuses mounts that
// receive mounts from the host.
const boxStage = "box-launch"

// boxConfig reads `noclip box start ID`. It uses only the environment's home
// and XDG folders and the box's settings file, never the hub's state.
func boxConfig(args []string, getenv func(string) string) (launch.Config, error) {
	if len(args) != 2 || args[0] != "start" || !launch.ValidID(args[1]) {
		return launch.Config{}, errors.New("usage: noclip box start ID")
	}
	home := getenv("HOME")
	xdg := func(key, fallback string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return filepath.Join(home, fallback)
	}
	runtime := getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		return launch.Config{}, errors.New("XDG_RUNTIME_DIR is not set")
	}
	configHome := xdg("XDG_CONFIG_HOME", ".config")
	s, err := launch.ReadSettings(configHome, args[1])
	if err != nil {
		return launch.Config{}, err
	}
	gnupg := xdg("GNUPGHOME", ".gnupg")
	// The settings name the hub's effective paths; these are its defaults and
	// the user's agent sockets. herdr's folder holds its socket, which drives
	// every pane; a box reaching ssh-agent could log in through sshd. The
	// launcher reserves the hub's binary itself.
	protected := []string{filepath.Join(configHome, "noclip"), filepath.Join(configHome, "herdr"), gnupg}
	if sock := getenv("SSH_AUTH_SOCK"); sock != "" {
		protected = append(protected, sock)
	}
	data := filepath.Join(xdg("XDG_DATA_HOME", ".local/share"), "noclip")
	return launch.Config{ID: args[1], Bwrap: "/usr/bin/bwrap", Home: home, Runtime: runtime, Data: data,
		State: s.State, Programs: filepath.Join(data, "box-programs"), Program: s.Program,
		Harnesses: s.Harnesses, Protected: append(protected, s.Protect...)}, nil
}
