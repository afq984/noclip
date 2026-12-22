package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/coder/websocket"
)

type recordedBox struct {
	Box, Label, Phase string
	Harnesses         []string
	PendingInstall    bool
}

// record writes a box as a hub would have left it behind.
func record(t *testing.T, f *apiFixture, b recordedBox) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.s.Store.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	names, _ := json.Marshal(b.Harnesses)
	config := t.TempDir()
	exec(`INSERT INTO boxes(id,label,created_at,phase,home,config_home,data_home,runtime_dir,state_dir,
		create_device,create_key,create_label,create_harnesses) VALUES(?,?,1,'creating','/h',?,'/d','/r','/s','phone',?,?,?)`,
		b.Box, b.Label, config, b.Box, b.Label, string(names))
	if b.Phase == "creating" {
		return
	}
	exec(`INSERT INTO box_settings VALUES(?,1,'program',?,'[]','/s','[]')`, b.Box, string(names))
	launched := b.Phase == "starting" || b.Phase == "running" || b.Phase == "stopping"
	exec(`UPDATE boxes SET desired_revision=1,launch_revision=CASE WHEN ? THEN 1 END,phase=? WHERE id=?`, launched, b.Phase, b.Box)
	if b.Phase == "running" {
		exec(`INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at) VALUES(?,'i',1,1,1)`, b.Box)
	}
	if b.Phase == "stopped" && !b.PendingInstall {
		dir := filepath.Join(config, "noclip", "boxes")
		data, _ := json.Marshal(launch.Settings{Program: "program", Harnesses: b.Harnesses, Picks: []string{}, State: "/s", Protect: []string{}})
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, b.Box+".json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// showRecorded puts the records in the list, as serve does at its start.
func showRecorded(t *testing.T, f *apiFixture) {
	t.Helper()
	all, err := boxes.Listed(t.Context(), f.s.Store)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range all {
		f.s.State.Box(b)
	}
}

// The mock's side is web/shared/box-examples.test.ts.
func TestSharedBoxExamples(t *testing.T) {
	data, err := os.ReadFile("../../../web/shared/testdata/box-examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Harnesses []any
		Examples  []struct {
			Name, Off      string
			Unsupported    bool
			Recorded       []recordedBox
			Send           []map[string]any
			Welcome, Boxes any
			Replies        []any
		}
	}
	if err := json.Unmarshal(data, &shared); err != nil {
		t.Fatal(err)
	}
	for _, e := range shared.Examples {
		t.Run(e.Name, func(t *testing.T) {
			f := newAPI(t)
			// The agent the mock's fixtures have, for a send that is accepted.
			if err := f.s.State.Observe(t.Context(), hub.Agent{M: "local", Term: "claude", Kind: "claude", Status: "idle",
				Conv: &hub.Conv{Key: "claude/fixture"}, Process: coordapi.AgentProcess{Boot: "boot", PID: 31, Start: 41}}); err != nil {
				t.Fatal(err)
			}
			if err := f.s.Store.InstallBoxes(); err != nil {
				t.Fatal(err)
			}
			for _, b := range e.Recorded {
				record(t, f, b)
			}
			showRecorded(t, f)
			if !e.Unsupported {
				f.s.Boxes = &Boxes{Off: e.Off}
			}
			c, welcome := connect3(t, f)
			send(t, c, map[string]any{"t": "resume", "id": "r"})
			snapshot := read(t, c)
			want := e.Welcome
			if told, ok := want.(map[string]any); ok {
				told["harnesses"] = shared.Harnesses
			}
			same(t, "welcome.boxes", welcome["boxes"], want)
			same(t, "boxes", snapshot["boxes"], e.Boxes)
			replies := []any{}
			for _, q := range e.Send {
				send(t, c, q)
				r := read(t, c)
				for get[string](r, "re") != q["id"] { // the hub's own messages
					r = read(t, c)
				}
				answer := map[string]any{"re": q["id"], "t": get[string](r, "t")}
				if answer["t"] == "err" {
					answer = map[string]any{"re": q["id"], "code": get[string](r, "code")}
				}
				replies = append(replies, answer)
			}
			if len(replies) > 0 || len(e.Replies) > 0 {
				same(t, "replies", raw(replies), e.Replies)
			}
		})
	}
}

func raw(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

// same compares a received value, absent when nil, with a decoded one.
func same(t *testing.T, what string, got json.RawMessage, want any) {
	t.Helper()
	var decoded any
	if got != nil {
		if err := json.Unmarshal(got, &decoded); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(decoded, want) {
		t.Errorf("%s: got %s, want %s", what, got, raw(want))
	}
}

// connect3 is an app that speaks version 3.
func connect3(t *testing.T, f *apiFixture) (*websocket.Conn, map[string]json.RawMessage) {
	t.Helper()
	c := dialFixture(t, f, websocket.CompressionDisabled)
	sig := signFixtureHello(t, f, read(t, c))
	send(t, c, map[string]any{"t": "auth", "proto": 3, "device": f.device.ID, "sig": sig})
	return c, read(t, c)
}
