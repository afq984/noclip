package api

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestAddHarness(t *testing.T) {
	f := newAPI(t)
	if err := f.s.Store.InstallBoxes(); err != nil {
		t.Fatal(err)
	}
	h := newBoxHub(t, f)
	record(t, f, h, recordedBox{Box: "b-1", Label: "one", Harnesses: []string{"codex"}, Phase: "running"})
	record(t, f, h, recordedBox{Box: "b-2", Label: "two", Harnesses: []string{"codex"}, Phase: "creating"})
	showRecorded(t, f)
	var fails error
	asked := 0
	adds := true
	f.s.Boxes = &Boxes{SetHarness: func(_ context.Context, box, harness string, on bool) error {
		if asked++; box != "b-1" || harness != "claude" || on != adds {
			t.Error("asked for", box, harness, on)
		}
		return fails
	}}
	as := *f
	c, welcome := connectWelcome(t, &as)
	if !get[bool](get[map[string]json.RawMessage](welcome, "boxes"), "addHarness") {
		t.Error("isn't offered")
	}
	send(t, c, map[string]any{"t": "resume", "id": "r"})
	read(t, c)
	ask := func(id, box, harness string) (code, msg string) {
		t.Helper()
		what := map[bool]string{true: "add", false: "remove"}[adds]
		send(t, c, map[string]any{"t": "box.harnesses." + what, "id": id, "box": box, "harness": harness})
		r := answered(t, c, id)
		if get[string](r, "t") == "ok" {
			return "ok", ""
		}
		return get[string](r, "code"), get[string](r, "msg")
	}
	for i, tc := range []struct{ box, harness, code string }{
		{"b-9", "claude", "not_found"},
		{"host", "claude", "not_found"},
		{"b-2", "claude", "not_found"},
		{"b-1", "", "bad_request"},
		{"b-1", "other", "bad_request"},
		{"b-1", "agy", "bad_request"}, // only for the host
	} {
		if code, _ := ask(string(rune('a'+i)), tc.box, tc.harness); code != tc.code {
			t.Error(tc, code)
		}
	}
	if asked != 0 {
		t.Fatal("a refused request reached the boxes")
	}
	if code, _ := ask("ok", "b-1", "claude"); code != "ok" || asked != 1 {
		t.Error(code, asked)
	}
	adds = false
	if code, _ := ask("back", "b-1", "claude"); code != "ok" || asked != 2 {
		t.Error(code, asked)
	}
	if code, _ := ask("none", "b-1", ""); code != "bad_request" {
		t.Error(code)
	}
	adds = true
	fails = NotSetUp("harness claude: no such file")
	if code, msg := ask("x", "b-1", "claude"); code != "box_failed" || msg != fails.Error() {
		t.Error(code, msg)
	}
	fails = errors.New("something private")
	if code, msg := ask("y", "b-1", "claude"); code != "box_failed" || msg != "box_failed" {
		t.Error(code, msg)
	}
	f.s.Boxes.SetHarness = nil
	if code, _ := ask("z", "b-1", "claude"); code != "not_supported" {
		t.Error(code)
	}
}
