package boxes

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
)

func TestListedAfterRestart(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	want := map[string]hub.Box{}
	expect := func(b box, phase, router, reason string, harnesses ...string) {
		if harnesses == nil {
			harnesses = []string{"codex", "agy"} // as configured
		}
		want[b.ID] = hub.Box{Box: b.ID, Label: b.Label, Harnesses: harnesses, Phase: phase, Router: router, Reason: reason, Created: b.CreatedAt,
			BindMounts: []hub.BindMount{}}
	}

	creating, _, err := f.create(ctx, CreateRequest{"device", "creating", "label", []string{"codex", "claude"}, nil, nil}, paths)
	check(t, err)
	expect(creating, "creating", "", "incomplete", "claude", "codex")
	// Committed, and its settings never reached the folder the unit reads.
	missing := f.stopped(t)
	expect(missing, "stopped", "", "pending_install")

	installed := f.stopped(t)
	config := t.TempDir()
	f.exec(t, "UPDATE boxes SET config_home=? WHERE id=?", config, installed.ID)
	dir := filepath.Join(config, "noclip", "boxes")
	check(t, os.MkdirAll(dir, 0700))
	data, err := json.Marshal(settings("v1"))
	check(t, err)
	check(t, os.WriteFile(filepath.Join(dir, installed.ID+".json"), data, 0600))
	expect(installed, "stopped", "", "")

	starting := f.stopped(t)
	check(t, f.starting(ctx, starting))
	expect(starting, "starting", "", "start_unconfirmed")
	stopping := f.live(t, "one")
	check(t, f.stopping(ctx, stopping))
	expect(stopping, "stopping", "", "stop_unconfirmed")
	expect(f.live(t, "two"), "running", "recovering", "")
	// It ran once, so its settings were installed: a missing file is no longer "pending".
	ran := f.live(t, "three")
	check(t, f.ended(ctx, ran, "unit exited", false))
	expect(ran, "stopped", "", "")
	deleting := f.stopped(t)
	check(t, f.deleting(ctx, deleting))
	// A box being deleted has no settings to read, so its creation's choice shows, sorted.
	expect(deleting, "deleting", "", "", "agy", "codex")

	got, err := Listed(ctx, f.db)
	check(t, err)
	if len(got) != len(want) || !slices.IsSortedFunc(got, func(a, b hub.Box) int { return strings.Compare(a.Box, b.Box) }) {
		t.Fatalf("got %d boxes, want %d, in ID order: %+v", len(got), len(want), got)
	}
	for _, b := range got {
		if !reflect.DeepEqual(b, want[b.Box]) {
			t.Errorf("got %+v, want %+v", b, want[b.Box])
		}
	}
	// Why the settings file can't be used is in the log.
	if line := "box " + missing.ID + " is not installed: "; !strings.Contains(logged.String(), line) {
		t.Errorf("log lacks %q:\n%s", line, &logged)
	}
}

// One record that can't be read closes its own box and no other, and the log
// says why.
func TestListedDamagedRecord(t *testing.T) {
	f := newFixture(t)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	good := f.live(t, "one")
	// Running with no instance, and a creation whose harness list isn't one.
	unbound := f.live(t, "two")
	f.exec(t, "DELETE FROM box_instances WHERE box=?", unbound.ID)
	numbers, _, err := f.create(t.Context(), CreateRequest{"device", "numbers", "odd", nil, nil, nil}, paths)
	check(t, err)
	f.exec(t, "UPDATE boxes SET create_harnesses='[1]' WHERE id=?", numbers.ID)

	got, err := Listed(t.Context(), f.db)
	check(t, err)
	want := map[string]hub.Box{
		good.ID:    {Box: good.ID, Label: "label", Harnesses: []string{"codex", "agy"}, Phase: "running", Router: "recovering", Created: good.CreatedAt, BindMounts: []hub.BindMount{}},
		unbound.ID: {Box: unbound.ID, Label: "label", Harnesses: []string{}, Phase: "running", Reason: "closed", Created: unbound.CreatedAt},
		numbers.ID: {Box: numbers.ID, Label: "odd", Harnesses: []string{}, Phase: "creating", Reason: "closed", Created: numbers.CreatedAt},
	}
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for _, b := range got {
		if !reflect.DeepEqual(b, want[b.Box]) {
			t.Errorf("got %+v, want %+v", b, want[b.Box])
		}
	}
	for _, line := range []string{"box " + unbound.ID + " is closed, its record can't be read: inconsistent box instance",
		"systemctl --user stop noclip-box@" + unbound.ID + ".service", "box " + numbers.ID + " is closed"} {
		if !strings.Contains(logged.String(), line) {
			t.Errorf("log lacks %q:\n%s", line, &logged)
		}
	}
}

func TestSendVersion(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	add := func(device, rid string, box any, version int) {
		var sha, agent, kind, reason, accepted any
		if box != nil {
			sha, agent, kind, reason, accepted = make([]byte, 32), "a", "prompt", "no", 1
		}
		f.exec(t, `INSERT INTO box_sends(device_id,rid,req_sha,box,agent,kind,reason,accepted_at,at,version)
			VALUES(?,?,?,?,?,?,?,?,1,?)`, device, "b"+strings.Repeat(rid, 64), sha, box, agent, kind, reason, accepted, version)
	}
	want := func(device string, v int64) {
		t.Helper()
		got, err := SendVersion(ctx, f.db, device)
		check(t, err)
		if got != v {
			t.Fatalf("%s: version %d, want %d", device, got, v)
		}
	}
	want("phone", 0)
	add("phone", "1", "b-1", 4)
	add("phone", "2", "b-1", 7)
	add("phone", "3", nil, 9) // a spent key is no message
	add("laptop", "4", "b-1", 12)
	want("phone", 7)
	want("laptop", 12)
}

// A hub that never served boxes has no tables, and listing adds none.
func TestListedWithoutTables(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	check(t, err)
	defer db.Close()
	got, err := Listed(t.Context(), db)
	version, err2 := SendVersion(t.Context(), db, "phone")
	found, err3 := hasTables(t.Context(), db)
	if got != nil || version != 0 || found || err != nil || err2 != nil || err3 != nil {
		t.Fatal(got, version, found, err, err2, err3)
	}
}
