package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
)

func TestUnitStatus(t *testing.T) {
	e := createEnv(t)
	t.Setenv("PATH", e.root)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+e.root+"/unused")
	createCheck(t, os.WriteFile(e.root+"/systemctl", []byte(`#!/bin/sh
printf '%s' "$*" > "$HOME/args"
printf '%s\n' "$PROPS"
test "$STATUS" = 0 || echo 'no bus' >&2
exit "$STATUS"
`), 0700))
	t.Setenv("STATUS", "0")
	ctx := t.Context()
	const id = "b-1"
	const name = "noclip-box@b-1.service"
	const idle = "Id=" + name + "\nLoadState=loaded\nActiveState=inactive\nSubState=dead\nJob=\nControlGroup="
	root := e.root + "/cg"
	createCheck(t, os.Mkdir(root, 0700))
	putTestFile(t, root+"/cgroup.controllers", "cpu")
	s := e.setup(t)
	for _, op := range []string{"start", "stop"} {
		_, err := s.Unit(ctx, id, op)
		createCheck(t, err)
		wantTestFile(t, e.root+"/home/args", "--user "+op+" "+name)
	}
	if _, err := s.Unit(ctx, "../other", "stop"); err == nil {
		t.Fatal("invalid unit")
	}
	for _, tc := range []struct{ desc, props, want string }{
		{"inactive", idle, ""},
		{"failed", strings.ReplaceAll(strings.ReplaceAll(idle, "inactive", "failed"), "dead", "failed"), ""},
		{"running", strings.ReplaceAll(strings.ReplaceAll(idle, "inactive", "active"), "dead", "running") + "\nInvocationID=abc", "abc"},
		{"start pending", strings.ReplaceAll(idle, "Job=", "Job=3"), "error"},
		{"job unknown", strings.ReplaceAll(idle, "Job=\n", ""), "error"},
		{"unit unknown", strings.ReplaceAll(idle, "loaded", "not-found"), "error"},
		{"wrong id", strings.ReplaceAll(idle, id, "b-2"), "error"},
		{"missing group", strings.ReplaceAll(idle, "ControlGroup=", ""), "error"},
		{"wrong state", strings.ReplaceAll(idle, "dead", "exited"), "error"},
		{"no invocation", strings.ReplaceAll(strings.ReplaceAll(idle, "inactive", "active"), "dead", "running"), "error"},
		{"failed but busy", strings.ReplaceAll(strings.ReplaceAll(idle, "inactive", "failed"), "dead", "failed") + "/live", "error"},
		{"gone", idle + "/user.slice/service", ""},
		{"no hierarchy", idle + "/gone", "error"},
		{"untrusted path", idle + "/../outside", "error"},
		{"descendants", idle + "/live", "error"},
		{"missing events", idle + "/live", "error"},
		{"empty", idle + "/live", ""},
		{"bus error", idle, "error"},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Setenv("PROPS", tc.props)
			path := root + "/live/cgroup.events"
			switch tc.desc {
			case "no hierarchy":
				createCheck(t, os.Remove(root+"/cgroup.controllers"))
				defer putTestFile(t, root+"/cgroup.controllers", "cpu")
			case "descendants", "failed but busy":
				putTestFile(t, path, "populated 1\nfrozen 0\n")
			case "missing events":
				createCheck(t, os.MkdirAll(filepath.Dir(path), 0700))
				os.Remove(path)
			case "empty":
				putTestFile(t, path, "populated 0\nfrozen 0\n")
			case "bus error":
				t.Setenv("STATUS", "1")
			}
			got, err := boxUnit(ctx, id, "show", root)
			if (err != nil) != (tc.want == "error") || err == nil && got != tc.want {
				t.Fatal(got, err)
			}
			if tc.desc == "bus error" && !strings.Contains(err.Error(), "no bus") {
				t.Fatal("systemctl's own words are lost:", err)
			}
			wantTestFile(t, e.root+"/home/args", "--user show --all -p Id,LoadState,ActiveState,SubState,Job,ControlGroup,InvocationID "+name)
		})
	}
	// The host after a stop that needed SIGKILL, or a crash: failed, with
	// nothing left in it. That is stopped.
	t.Setenv("STATUS", "0")
	t.Setenv("PROPS", "Id=noclip-host.service\nLoadState=loaded\nActiveState=failed\nSubState=failed\nResult=signal\nJob=\nControlGroup=")
	if got, err := boxUnit(ctx, launch.HostID, "show", root); got != "" || err != nil {
		t.Fatal(got, err)
	}
}

func TestUnitPublication(t *testing.T) {
	e := createEnv(t)
	id := e.done(t, "").ID
	file := e.file(id)
	ctx := t.Context()
	old := mustCreateRead(t, file)
	createCheck(t, os.MkdirAll(e.root+"/state/boxes/"+id, 0700))
	createCheck(t, os.MkdirAll(e.root+"/run/noclip/boxes/"+id, 0700))
	createCheck(t, os.Remove(e.home(id)+loginA))
	t.Setenv("SSH_AUTH_SOCK", e.root+"/new.sock")
	e.restart(t)
	again, err := e.create(t)
	if err != nil || again.Pending || again.ID != id {
		t.Fatal(again, err)
	}
	wantTestFile(t, file, string(old))
	attempts := 0
	try := func() {
		t.Helper()
		s := e.setup(t)
		s.Prepare = nil
		s.Unit = func(_ context.Context, unit, op string) (string, error) {
			if id != unit {
				t.Fatal(unit)
			}
			if op == "start" {
				attempts++
				return "", errors.New("exit immediately")
			}
			return "", nil
		}
		if err := e.m.SetRunning(ctx, id, s, true); err == nil {
			t.Fatal("unexpected start")
		}
	}
	try()
	e.row(t, id, "stopped", 2)
	moved, err := launch.ReadSettings(e.root+"/cfg", id)
	createCheck(t, err)
	if attempts != 1 || !reflect.DeepEqual(moved.Protect, e.setup(t).Settings.Protect) {
		t.Fatal("missing new protection", moved, attempts)
	}
	t.Setenv("SSH_AUTH_SOCK", "")
	createCheck(t, os.Rename(e.home(id), e.root+"/saved"))
	try()
	if attempts != 1 {
		t.Fatal("started with missing home")
	}
	if _, err := os.Stat(e.home(id)); !os.IsNotExist(err) {
		t.Fatal("recreated home", err)
	}
	createCheck(t, os.Rename(e.root+"/saved", e.home(id)))
	createCheck(t, os.Remove(file))
	try()
	if attempts != 2 {
		t.Fatal("did not publish missing settings")
	}
	wantTestFile(t, file, string(old))
	orig := embeddedBox
	defer func() { embeddedBox = orig }()
	embeddedBox = []byte("new version for installation only")
	e.restart(t)
	again, err = e.create(t)
	if err != nil || again.Pending {
		t.Fatal(again, err)
	}
	try()
	try()
	e.row(t, id, "stopped", 4)
	got, err := launch.ReadSettings(e.root+"/cfg", id)
	createCheck(t, err)
	want := e.setup(t).Settings
	want.Harnesses = []string{"claude", "codex"}
	if !reflect.DeepEqual(got, want) || attempts != 4 {
		t.Fatal(got, attempts)
	}
	wantTestFile(t, e.root+"/data/noclip/box-programs/"+want.Program, string(embeddedBox))
	if _, err := os.Stat(e.home(id) + loginA); !os.IsNotExist(err) {
		t.Fatal("copied again", err)
	}
}
