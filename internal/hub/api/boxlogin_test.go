package api

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes"
)

// box.copyLogin copies only into a box that runs, only what the app named, and
// a refusal says nothing of what went wrong inside.
func TestCopyLogin(t *testing.T) {
	f := newAPI(t)
	if err := f.s.Store.InstallBoxes(); err != nil {
		t.Fatal(err)
	}
	h := newBoxHub(t, f)
	record(t, f, h, recordedBox{Box: "b-1", Label: "one", Harnesses: []string{"claude"}, Phase: "running"})
	record(t, f, h, recordedBox{Box: "b-2", Label: "two", Harnesses: []string{"claude"}, Phase: "stopped"})
	showRecorded(t, f)
	var fails error
	asked := 0
	f.s.Boxes = &Boxes{CopyLogin: func(_ context.Context, device, box string, names []string) (map[string]string, error) {
		asked++
		if device != f.device.ID || box != "b-1" || len(names) != 1 || names[0] != "claude" {
			t.Error("asked for", device, box, names)
		}
		return map[string]string{"claude": "copied"}, fails
	}}
	as := *f
	c, _ := connectWelcome(t, &as)
	send(t, c, map[string]any{"t": "resume", "id": "r"})
	read(t, c)
	ask := func(id, box string, names ...string) map[string]string {
		t.Helper()
		send(t, c, map[string]any{"t": "box.copyLogin", "id": id, "box": box, "harnesses": names})
		r := answered(t, c, id)
		return map[string]string{"code": get[string](r, "code"), "copied": get[map[string]string](r, "logins")["claude"]}
	}
	refused := func(code string) map[string]string { return map[string]string{"code": code, "copied": ""} }
	for i, tc := range []struct {
		box   string
		names []string
		code  string
	}{
		{"b-9", []string{"claude"}, "not_found"},
		{"host", []string{"claude"}, "not_found"},
		{"b-1", nil, "bad_request"},
		{"b-1", []string{"claude", "claude"}, "bad_request"},
		{"b-2", []string{"claude"}, "box_unavailable"},
	} {
		if got := ask(string(rune('a'+i)), tc.box, tc.names...); !maps.Equal(got, refused(tc.code)) {
			t.Fatal(tc.box, tc.names, got)
		}
	}
	if asked != 0 {
		t.Fatal("a refused request reached the boxes")
	}
	if got := ask("ok", "b-1", "claude"); got["copied"] != "copied" {
		t.Fatal(got)
	}
	for i, tc := range []struct {
		err  error
		code string
	}{
		{boxes.ErrNoLogin, "bad_request"},
		{boxes.ErrNotOpen, "box_unavailable"},
		{errors.New("something private"), "internal"},
	} {
		fails = tc.err
		if got := ask(string(rune('x'+i)), "b-1", "claude"); !maps.Equal(got, refused(tc.code)) {
			t.Fatal(tc.err, got)
		}
	}
}
