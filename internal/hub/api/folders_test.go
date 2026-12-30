package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/boxes/folder"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == boxes.FolderWorkerArg {
		boxes.FolderWorker()
		return
	}
	os.Exit(m.Run())
}

func TestFolderRequests(t *testing.T) {
	f := newAPI(t)
	check(t, f.s.Store.InstallBoxes())
	home := t.TempDir()
	check(t, os.Mkdir(home+"/real", 0700))
	check(t, os.Symlink("real", home+"/link"))
	check(t, os.Mkdir(home+"/.hidden", 0700))
	check(t, os.Mkdir(home+"/bad\n", 0700))
	check(t, os.WriteFile(home+"/file", nil, 0600))
	f.s.Boxes = &Boxes{Files: (&HostFiles{}).Open, Folders: boxes.NewFolderBrowser(f.s.Store, home, t.TempDir(), t.TempDir(), t.TempDir())}
	c, welcome := connectWelcome(t, f)
	if !strings.Contains(string(welcome["boxes"]), `"folders":true`) || !strings.Contains(string(welcome["boxes"]), `"browse":true`) {
		t.Fatal(string(welcome["boxes"]))
	}
	c.SetReadLimit(1 << 20)
	n := 0
	ask := func(box, op string, folder any, name string) map[string]json.RawMessage {
		n++
		id := strconv.Itoa(n)
		send(t, c, map[string]any{"t": "folder." + op, "id": id, "box": box, "folder": folder, "name": name})
		m := read(t, c)
		if get[string](m, "re") != id {
			t.Fatal(string(raw(m)))
		}
		return m
	}
	m := ask("host", "list", "", "")
	if m["path"] != nil || get[string](m, "t") != "folder.listed" || get[string](m, "folder") != "~" || string(m["rows"]) != `[{"name":"link","to":"~/real"},{"name":"real"}]` || get[int](m, "total") != 2 || get[int](m, "left") != 1 || get[int](m, "hidden") != 1 {
		t.Fatal(string(raw(m)))
	}
	check(t, os.Chtimes(home+"/file", time.Unix(0, 0), time.Unix(0, 0)))
	send(t, c, map[string]any{"t": "folder.list", "id": "browse", "box": "host", "folder": "~", "files": true})
	m = read(t, c)
	rows := get[[]map[string]json.RawMessage](m, "rows")
	if get[string](m, "path") != home || len(rows) != 3 || get[string](rows[2], "name") != "file" ||
		!get[bool](rows[2], "file") || string(rows[2]["size"]) != "0" || string(rows[2]["modified"]) != "0" {
		t.Fatal(string(raw(m)))
	}
	check(t, os.Remove(home+"/file"))
	check(t, os.Mkdir(home+"/file", 0700))
	send(t, c, map[string]any{"t": "file.open", "id": "open", "m": "box:host", "path": get[string](m, "path") + "/file"})
	if got := string(raw(read(t, c))); !strings.Contains(got, `"error":"folder"`) {
		t.Fatal(got)
	}
	m = ask("host", "create", "~/link", "new")
	if get[string](m, "t") != "folder.created" || get[string](m, "folder") != "~/real/new" {
		t.Fatal(string(raw(m)))
	}
	m = ask("host", "list", "link", "")
	if get[string](m, "from") != "~/link" || string(m["rows"]) != `[{"name":"new"}]` {
		t.Fatal(string(raw(m)))
	}
	m = ask("host", "create", "link", "new")
	detail := get[map[string]string](m, "detail")
	if detail["reason"] != "folder" || detail["why"] != "exists" || detail["from"] != "~/link" || detail["folder"] != "~/real" {
		t.Fatal(string(raw(m)))
	}
	if m = ask("host", "create", nil, "oops"); get[string](m, "code") != "bad_request" {
		t.Fatal(string(raw(m)))
	}
	if m = ask("b-other", "create", "", "oops"); get[string](m, "code") != "not_supported" {
		t.Fatal(string(raw(m)))
	}
	if _, err := os.Stat(home + "/oops"); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestBoxFolderRequests(t *testing.T) {
	f := newAPI(t)
	var listed folder.Query
	var answer error
	var stop func()
	f.s.Boxes = &Boxes{ListFolder: func(_ context.Context, id string, q folder.Query) (folder.Page, error) {
		if stop != nil {
			stop()
		}
		listed = q
		return folder.Page{Folder: "~", Rows: []folder.Row{{Name: "a"}}}, answer
	}}
	b := hub.Box{Box: "b-aaaaaaaaaaaaaaaaaaaaaaaaaa", Label: "work", Phase: "running"}
	f.s.State.Box(b)
	c, welcome := connectWelcome(t, f)
	if !strings.Contains(string(welcome["boxes"]), `"boxFolders":true`) {
		t.Fatal(string(welcome["boxes"]))
	}
	n := 0
	ask := func(t_, box string) string {
		n++
		send(t, c, map[string]any{"t": t_, "id": strconv.Itoa(n), "box": box, "folder": "~", "files": true, "name": "x"})
		return string(raw(read(t, c)))
	}
	if got := ask("folder.list", b.Box); !strings.Contains(got, `"t":"folder.listed"`) || !strings.Contains(got, `"rows":[{"name":"a"}]`) || !listed.Files {
		t.Fatal(got)
	}
	if got := ask("folder.create", b.Box); !strings.Contains(got, "not_supported") {
		t.Fatal(got)
	}
	if got := ask("folder.list", "b-bbbbbbbbbbbbbbbbbbbbbbbbbb"); !strings.Contains(got, "not_found") {
		t.Fatal(got)
	}
	for err, want := range map[error]string{
		&boxes.FolderError{Why: "missing", Folder: "~"}: `"why":"missing"`,
		boxes.ErrNotOpen:         `"reason":"recovering"`,
		client.ErrNoAttach:       `"reason":"restart"`,
		context.DeadlineExceeded: `"why":"slow"`,
		errors.New("boom"):       `"why":"failed"`,
	} {
		answer = err
		if got := ask("folder.list", b.Box); !strings.Contains(got, want) || strings.Contains(got, "boom") {
			t.Fatal(err, got)
		}
	}
	answer = errors.New("connection reset")
	stop = func() { stopped := b; stopped.Phase = "stopped"; f.s.State.Box(stopped) }
	// Both the interrupted listing and a later request report the stop.
	for range 2 {
		got := ask("folder.list", b.Box)
		for strings.Contains(got, `"t":"state`) {
			got = string(raw(read(t, c)))
		}
		if !strings.Contains(got, `"reason":"stopped"`) {
			t.Fatal(got)
		}
	}
}
