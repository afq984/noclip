package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
)

func TestBindMountRequests(t *testing.T) {
	f := newAPI(t)
	check(t, f.s.Store.InstallBoxes())
	asked := make(chan string, 10)
	f.s.Boxes = &Boxes{
		Bind: func(_ context.Context, box, folder string, write bool) (boxes.BindFolder, error) {
			asked <- fmt.Sprint("add ", box, " ", folder, " ", write)
			if folder == "/proc" {
				return boxes.BindFolder{}, &boxes.FolderError{Why: "holds", What: "system", Folder: folder}
			}
			return boxes.BindFolder{Folder: "~/code", Keys: []string{"~/.ssh"}}, nil
		},
		Unbind: func(_ context.Context, box, path string) error {
			asked <- "remove " + box + " " + path
			if path == "~/late" {
				return sql.ErrNoRows
			}
			return nil
		},
	}
	f.s.Boxes.Create = func(_ context.Context, q boxes.CreateRequest) (boxes.Creation, error) {
		if len(q.BindMounts) != 1 || !q.BindMounts[0].Write {
			return boxes.Creation{}, fmt.Errorf("asked %+v", q.BindMounts)
		}
		return boxes.Creation{}, &boxes.FolderError{Why: "missing", Folder: q.BindMounts[0].Path}
	}
	f.s.State.Box(hub.Box{Box: "b-1", Harnesses: []string{}, Phase: "stopped"})
	c, welcome := connectWelcome(t, f)
	if !strings.Contains(string(welcome["boxes"]), `"bindMounts":true`) {
		t.Fatal(string(welcome["boxes"]))
	}
	n := 0
	for _, want := range []struct {
		op, body, reply, asked string
	}{
		{"add", `"box":"b-1","path":"~/code","write":true`, `"path":"~/code"`, "add b-1 ~/code true"},
		{"add", `"path":"/home/me/code"`, `"keys":["~/.ssh"]`, "add  /home/me/code false"},
		{"add", `"box":"b-1","path":"/proc"`, `"what":"system"`, "add b-1 /proc false"},
		{"add", `"box":"host","path":"~/code"`, `"not_found"`, ""},
		{"add", `"box":"b-none","path":"~/code"`, `"not_found"`, ""},
		{"add", `"box":"b-1","path":"~/code","write":"yes"`, `"bad_request"`, ""},
		{"add", `"box":null,"path":"~/code"`, `"bad_request"`, ""},
		{"add", `"box":"b-1"`, `"bad_request"`, ""},
		{"remove", `"box":"b-1","path":"~/code"`, `"t":"ok"`, "remove b-1 ~/code"},
		{"remove", `"box":"b-1","path":"~/late"`, `"not_found"`, "remove b-1 ~/late"},
		{"remove", `"path":"~/code"`, `"bad_request"`, ""},
	} {
		n++
		id := strconv.Itoa(n)
		send(t, c, json.RawMessage(`{"t":"box.bindMounts.`+want.op+`","id":"`+id+`",`+want.body+`}`))
		m := read(t, c)
		for get[string](m, "re") != id {
			m = read(t, c)
		}
		got := ""
		select {
		case got = <-asked:
		default:
		}
		if !strings.Contains(string(raw(m)), want.reply) || got != want.asked {
			t.Errorf("%s %s: %s, asked %q", want.op, want.body, raw(m), got)
		}
	}
	// box.create passes its folders on, and says which one was refused.
	for _, want := range []struct{ body, reply string }{
		{`"bindMounts":[{"path":"~/code","write":true}]`, `"folder":"~/code"`},
		{`"bindMounts":null`, `"bad_request"`},
		{`"bindMounts":[{"write":true}]`, `"bad_request"`},
	} {
		n++
		id := strconv.Itoa(n)
		send(t, c, json.RawMessage(`{"t":"box.create","id":"`+id+`","key":"k`+id+`","label":"new","harnesses":[],`+want.body+`}`))
		m := read(t, c)
		for get[string](m, "re") != id {
			m = read(t, c)
		}
		if !strings.Contains(string(raw(m)), want.reply) {
			t.Errorf("create %s: %s", want.body, raw(m))
		}
	}
}
