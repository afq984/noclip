package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/afq984/noclip/internal/box/launch"
)

// The launcher's internal stages. `noclip box start` execs pasta, which runs
// the network stage, `noclip box-net PID UID GID NETNS PREFIXES box-launch
// start ID` (launch.Network); its private step runs the inner stage,
// `noclip box-launch M N start ID`, M and N descriptors for the mount
// namespace the step left and the network namespace it kept. Run by hand,
// each refuses (launch.Network, launch.Entered).
const (
	netStage = "box-net"
	boxStage = "box-launch"
)

// startFailed ends a stage of the launcher of a box, or of the host's, that
// couldn't go on, and leaves why for the hub.
func startFailed(what, id string, err error) {
	fmt.Fprintf(os.Stderr, "noclip %s: %v\n", what, err)
	launch.StartFailed(os.Getenv("XDG_RUNTIME_DIR"), id, err)
	os.Exit(1)
}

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
	dataHome := xdg("XDG_DATA_HOME", ".local/share")
	data := filepath.Join(dataHome, "noclip")
	exempt := launch.BindExemptions(configHome, dataHome)
	var bindsError string
	binds, err := launch.ReadBindMounts(configHome, args[1])
	if err != nil {
		bindsError = err.Error()
	}
	return launch.Config{ID: args[1], BindMounts: binds, BindExempt: exempt, BindMountsError: bindsError, Bwrap: "/usr/bin/bwrap", Home: home, Runtime: runtime, Data: data,
		State: s.State, Programs: filepath.Join(data, "box-programs"), Program: s.Program,
		Harnesses: s.Harnesses, Protected: append(protected, s.Protect...)}, nil
}
