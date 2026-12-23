package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
)

// lingerTimeout bounds loginctl, so a stuck logind can't hold up the rest of doctor.
var lingerTimeout = 2 * time.Second

// setupStatus reports the hub's installation and host checks to noclip doctor.
type setupStatus struct {
	Linger   string `json:"linger"`   // "yes", "no" or "unknown"
	Binary   string `json:"binary"`   // "same as the running hub", "differs from the running hub", "missing" or "unknown"
	HubUnit  string `json:"hubUnit"`  // "installed", "differs", "missing" or "unknown"
	BoxUnit  string `json:"boxUnit"`  // "installed", "differs", "missing" or "unknown"
	HostUnit string `json:"hostUnit"` // "installed", "differs", "missing" or "unknown"
	Resolver string `json:"resolver"` // "ok" or why boxes can't start
}

// Only a launch refusal matters here. A missing IPv4 nameserver can
// leave the box without DNS, but the box still starts.
func resolverStatus() string {
	if _, err := launch.CheckResolver(); err != nil {
		return "boxes can't start on this host: " + err.Error()
	}
	return "ok"
}

// readSetupStatus reads what setup installed under home and config, comparing the binary with exe,
// the running hub's own bytes. It only reads; it never changes anything.
func readSetupStatus(ctx context.Context, home, config string, exe []byte) setupStatus {
	linger := "unknown"
	ctx, cancel := context.WithTimeout(ctx, lingerTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "loginctl", "show-user", strconv.Itoa(os.Getuid()), "-p", "Linger")
	cmd.Stderr = io.Discard
	if out, err := cmd.Output(); err == nil {
		switch strings.TrimSpace(string(out)) {
		case "Linger=yes":
			linger = "yes"
		case "Linger=no":
			linger = "no"
		}
	}
	binary := "unknown"
	if data, err := os.ReadFile(home + "/.local/bin/noclip"); err != nil {
		if os.IsNotExist(err) {
			binary = "missing"
		}
	} else if exe != nil {
		if bytes.Equal(data, exe) {
			binary = "same as the running hub"
		} else {
			binary = "differs from the running hub"
		}
	}
	return setupStatus{
		Linger:   linger,
		Binary:   binary,
		HubUnit:  unitStatus(config+"/systemd/user/noclip.service", hubUnit),
		BoxUnit:  unitStatus(config+"/systemd/user/noclip-box@.service", []byte(launch.UnitTemplate)),
		HostUnit: unitStatus(config+"/systemd/user/noclip-host.service", []byte(launch.HostUnit)),
		Resolver: resolverStatus(),
	}
}

// unitStatus compares the file at path with want.
func unitStatus(path string, want []byte) string {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "missing"
		}
		return "unknown"
	}
	if bytes.Equal(data, want) {
		return "installed"
	}
	return "differs"
}
