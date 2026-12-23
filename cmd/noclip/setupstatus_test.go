package main

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
)

func TestReadSetupStatus(t *testing.T) {
	if resolverRoot(t) == "" {
		return
	}
	fakeLoginctl := func(t *testing.T, reply, code string) {
		t.Helper()
		tools := t.TempDir() + "/tools"
		if err := os.MkdirAll(tools, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tools+"/loginctl", []byte("#!/bin/sh\n[ \"$#\" -eq 4 ] && [ \"$1\" = show-user ] && [ \"$2\" = \"$WANT_UID\" ] && [ \"$3\" = -p ] && [ \"$4\" = Linger ] || { echo \"unexpected arguments: $*\" >&2; exit 97; }\n[ -z \"$HANG\" ] || while :; do :; done\necho \"$REPLY\"\nexit \"$CODE\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", tools)
		t.Setenv("REPLY", reply)
		t.Setenv("CODE", code)
		t.Setenv("WANT_UID", strconv.Itoa(os.Getuid()))
	}
	install := func(t *testing.T, home, config string, bin, hub, box, host []byte) {
		t.Helper()
		if err := os.MkdirAll(home+"/.local/bin", 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(config+"/systemd/user", 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(home+"/.local/bin/noclip", bin, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(config+"/systemd/user/noclip.service", hub, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(config+"/systemd/user/noclip-box@.service", box, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(config+"/systemd/user/noclip-host.service", host, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("nothing installed", func(t *testing.T) {
		home, config := t.TempDir(), t.TempDir()
		fakeLoginctl(t, "Linger=no", "0")
		got := readSetupStatus(context.Background(), home, config, []byte("running hub"))
		want := setupStatus{Linger: "no", Binary: "missing", HubUnit: "missing", BoxUnit: "missing", HostUnit: "missing", Resolver: "ok"}
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})
	t.Run("everything installed and equal", func(t *testing.T) {
		home, config := t.TempDir(), t.TempDir()
		fakeLoginctl(t, "Linger=yes", "0")
		exe := []byte("running hub")
		install(t, home, config, exe, hubUnit, []byte(launch.UnitTemplate), []byte(launch.HostUnit))
		got := readSetupStatus(context.Background(), home, config, exe)
		want := setupStatus{Linger: "yes", Binary: "same as the running hub", HubUnit: "installed", BoxUnit: "installed", HostUnit: "installed", Resolver: "ok"}
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})
	t.Run("everything installed but differs", func(t *testing.T) {
		home, config := t.TempDir(), t.TempDir()
		fakeLoginctl(t, "Linger=yes", "0")
		install(t, home, config, []byte("old binary"), []byte("old hub unit"), []byte("old box unit"), []byte("old host unit"))
		got := readSetupStatus(context.Background(), home, config, []byte("running hub"))
		want := setupStatus{Linger: "yes", Binary: "differs from the running hub", HubUnit: "differs", BoxUnit: "differs", HostUnit: "differs", Resolver: "ok"}
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})
	t.Run("loginctl fails", func(t *testing.T) {
		home, config := t.TempDir(), t.TempDir()
		fakeLoginctl(t, "Linger=yes", "1")
		if got := readSetupStatus(context.Background(), home, config, []byte("running hub")).Linger; got != "unknown" {
			t.Errorf("Linger got %q, want %q", got, "unknown")
		}
	})
	t.Run("loginctl prints something else", func(t *testing.T) {
		home, config := t.TempDir(), t.TempDir()
		fakeLoginctl(t, "Linger=maybe", "0")
		if got := readSetupStatus(context.Background(), home, config, []byte("running hub")).Linger; got != "unknown" {
			t.Errorf("Linger got %q, want %q", got, "unknown")
		}
	})
	t.Run("exe is nil", func(t *testing.T) {
		home, config := t.TempDir(), t.TempDir()
		fakeLoginctl(t, "Linger=yes", "0")
		exe := []byte("running hub")
		install(t, home, config, exe, hubUnit, []byte(launch.UnitTemplate), []byte(launch.HostUnit))
		if got := readSetupStatus(context.Background(), home, config, nil).Binary; got != "unknown" {
			t.Errorf("Binary got %q, want %q", got, "unknown")
		}
	})
	t.Run("loginctl hangs", func(t *testing.T) {
		home, config := t.TempDir(), t.TempDir()
		fakeLoginctl(t, "Linger=yes", "0")
		t.Setenv("HANG", "1")
		old := lingerTimeout
		lingerTimeout = 100 * time.Millisecond
		t.Cleanup(func() { lingerTimeout = old })
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		start := time.Now()
		if got := readSetupStatus(ctx, home, config, []byte("running hub")).Linger; got != "unknown" {
			t.Errorf("Linger got %q, want %q", got, "unknown")
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("readSetupStatus took %v", d)
		}
	})
	t.Run("hub unit is a folder", func(t *testing.T) {
		home, config := t.TempDir(), t.TempDir()
		fakeLoginctl(t, "Linger=yes", "0")
		if err := os.MkdirAll(config+"/systemd/user/noclip.service", 0755); err != nil {
			t.Fatal(err)
		}
		if got := readSetupStatus(context.Background(), home, config, []byte("running hub")).HubUnit; got != "unknown" {
			t.Errorf("HubUnit got %q, want %q", got, "unknown")
		}
	})
	t.Run("installed binary is a folder", func(t *testing.T) {
		home, config := t.TempDir(), t.TempDir()
		fakeLoginctl(t, "Linger=yes", "0")
		if err := os.MkdirAll(home+"/.local/bin/noclip", 0755); err != nil {
			t.Fatal(err)
		}
		if got := readSetupStatus(context.Background(), home, config, []byte("running hub")).Binary; got != "unknown" {
			t.Errorf("Binary got %q, want %q", got, "unknown")
		}
	})
}
