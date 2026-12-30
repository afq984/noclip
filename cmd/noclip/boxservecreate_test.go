package main

import (
	"cmp"
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/store"
)

// The first box on a host that never used boxes, through `noclip serve`: turning
// boxes on can fail and be tried again, and every device sees the box at once.
func TestServeCreatesTheFirstBox(t *testing.T) {
	s := newServe(t)
	const secret = "login-secret-marker"
	putTestFile(t, s.root+"/home"+loginA, secret)
	putTestFile(t, s.root+"/home"+loginB, secret)
	other, err := boxes.LockRuntime(s.root + "/run")
	createCheck(t, err)
	s.up()
	mobile, tablet := s.phone(t), s.phone(t)
	var seen []string
	// next reads until a message the phone hasn't had, noting the boxes it is told.
	next := func(p *phone) map[string]json.RawMessage {
		t.Helper()
		select {
		case m := <-p.messages:
			for _, b := range value[[]hub.Box](m, "boxUpsert") {
				if p == tablet {
					seen = append(seen, b.Phase+" "+b.Reason)
				}
			}
			return m
		case <-time.After(12 * time.Second):
			t.Fatal("phone timed out")
			return nil
		}
	}
	asked := 0
	create := func(p *phone, key string, names ...string) map[string]json.RawMessage {
		t.Helper()
		asked++ // a connection takes each request id once
		id := "c" + strconv.Itoa(asked)
		p.send(t, map[string]any{"t": "box.create", "id": id, "key": key, "label": "work", "harnesses": names})
		for {
			if m := next(p); value[string](m, "re") == id {
				return m
			}
		}
	}

	r := create(mobile, "k1", "claude")
	if value[string](r, "code") != "box_failed" || !strings.Contains(value[string](r, "msg"), "serving one hub") {
		t.Fatal(mustJSON(r))
	}
	other.Close()
	// An app can ask for a harness that this hub doesn't know. Nothing
	// is saved or copied, and the same key can make a supported box.
	r = create(mobile, "k1", "claude", "other")
	if value[string](r, "code") != "bad_request" {
		t.Fatal(mustJSON(r))
	}
	r = create(mobile, "k1", "claude")
	id := value[string](r, "box")
	if value[string](r, "t") != "ok" || id == "" || r["noLogin"] != nil {
		t.Fatal(mustJSON(r))
	}
	home := s.root + "/data/noclip/boxes/" + id + "/home"
	wantTestFile(t, home+loginA, secret)
	if _, err := os.Stat(home + loginB); !os.IsNotExist(err) {
		t.Fatal("unexpected Codex login", err)
	}
	s.locked(true)
	for len(seen) < 2 {
		next(tablet)
	}
	if !slices.Equal(seen, []string{"creating ", "stopped "}) {
		t.Fatalf("the other device saw %q", seen)
	}
	if again := create(mobile, "k1", "claude"); value[string](again, "box") != id || again["noLogin"] != nil {
		t.Fatal(mustJSON(again))
	}
	out := s.stop()
	if strings.Contains(out, secret) {
		t.Fatal("a login in the log")
	}
	s.noUnitChanges()

	// The box is there when the hub starts again.
	s.up()
	_, snapshot := s.app(t)
	var listed []hub.Box
	createCheck(t, json.Unmarshal(snapshot["boxes"], &listed))
	if len(listed) != 1 || listed[0].Box != id || listed[0].Phase != "stopped" || listed[0].Reason != "" {
		t.Fatalf("boxes: %s", snapshot["boxes"])
	}
	s.stop()
}

// Box tables that can't be made refuse the box. The app gets no database text;
// the log does.
func TestServeCreateKeepsDatabaseTextInTheLog(t *testing.T) {
	s := newServe(t)
	db, err := store.Open(s.root + "/state")
	createCheck(t, err)
	_, err = db.DB.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON meta WHEN NEW.k='box_schema' BEGIN SELECT RAISE(ABORT,'database-text-marker'); END`)
	createCheck(t, err)
	createCheck(t, db.Close())
	s.up()
	p := s.phone(t)
	p.send(t, map[string]any{"t": "box.create", "id": "c", "key": "k1", "label": "work"})
	for {
		select {
		case m := <-p.messages:
			if value[string](m, "re") != "c" {
				continue
			}
			if value[string](m, "code") != "box_failed" || value[string](m, "msg") != "the hub can't set up its box records" {
				t.Fatal(mustJSON(m))
			}
		case <-time.After(12 * time.Second):
			t.Fatal("phone timed out")
		}
		break
	}
	if out := s.stop(); !strings.Contains(out, "database-text-marker") {
		t.Fatalf("the log doesn't say why: %q", out)
	}
}

// What would stop every creation is found before the box is saved: nothing that
// can't be removed is left, and the same key works once it's put right.
func TestServeCreateLeavesNoDeadBox(t *testing.T) {
	group := func(path string) (func(*serveEnv), func(*serveEnv)) {
		return func(s *serveEnv) {
				createCheck(t, os.MkdirAll(s.root+path, 0700))
				createCheck(t, os.Chmod(s.root+path, 0770))
			}, func(s *serveEnv) {
				createCheck(t, os.Chmod(s.root+path, 0700))
			}
	}
	cfgBreak, cfgFix := group("/cfg/noclip")
	dataBreak, dataFix := group("/data/noclip")
	for _, tc := range []struct {
		name        string
		wreck, fix  func(*serveEnv)
		says, login string
	}{
		{"config folder writable by the group", cfgBreak, cfgFix, "/cfg/noclip", ""},
		{"data folder writable by the group", dataBreak, dataFix, "/data/noclip", ""},
		{"a login that is a link", func(s *serveEnv) {
			putTestFile(t, s.root+"/home/dotfiles/auth.json", "x")
			createCheck(t, os.Remove(s.root+"/home"+loginA))
			createCheck(t, os.Symlink("../dotfiles/auth.json", s.root+"/home"+loginA))
		}, func(s *serveEnv) {
			createCheck(t, os.Remove(s.root+"/home"+loginA))
			putTestFile(t, s.root+"/home"+loginA, "secret-login")
		}, loginA[1:], loginA[1:]},
		{"a login that can't be read", func(s *serveEnv) {
			createCheck(t, os.Chmod(s.root+"/home"+loginA, 0))
		}, func(s *serveEnv) { createCheck(t, os.Chmod(s.root+"/home"+loginA, 0600)) }, loginA[1:], loginA[1:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServe(t)
			putTestFile(t, s.root+"/home"+loginA, "secret-login")
			tc.wreck(s)
			s.up()
			p := s.phone(t)
			asked := 0
			create := func(key string) map[string]json.RawMessage {
				t.Helper()
				asked++
				id := "c" + strconv.Itoa(asked)
				// A harness named twice is one.
				p.send(t, map[string]any{"t": "box.create", "id": id, "key": key, "label": "work", "harnesses": []string{"claude", "claude"}})
				for {
					select {
					case m := <-p.messages:
						if len(value[[]hub.Box](m, "boxUpsert")) > 0 && asked < 3 {
							t.Fatalf("a box was saved: %s", mustJSON(m))
						}
						if value[string](m, "re") == id {
							return m
						}
					case <-time.After(12 * time.Second):
						t.Fatal("phone timed out")
					}
				}
			}
			for _, key := range []string{"k1", "k2"} {
				r := create(key)
				d := value[map[string]string](r, "detail")
				if value[string](r, "code") != "box_failed" || d["reason"] != "setup" || d["box"] != "" || d["file"] != tc.login ||
					!strings.Contains(value[string](r, "msg"), tc.says) {
					t.Fatal(mustJSON(r))
				}
			}
			tc.fix(s)
			r := create("k1")
			id := value[string](r, "box")
			if value[string](r, "t") != "ok" || id == "" {
				t.Fatal(mustJSON(r))
			}
			// The box is made: what would stop a new one still finds it by its key.
			tc.wreck(s)
			if r := create("k1"); cmp.Or(value[string](r, "box"), value[map[string]string](r, "detail")["box"]) != id {
				t.Fatal(mustJSON(r))
			}
			tc.fix(s)
			if out := s.stop(); strings.Contains(out, "secret-login") {
				t.Fatal("a login in the log")
			}
		})
	}
}

// box.start and box.stop reach the unit through `noclip serve`. The fake user
// manager starts nothing, so the start fails.
func TestServeStartsAndStops(t *testing.T) {
	s := newServe(t)
	s.up()
	p := s.phone(t)
	asked := 0
	ask := func(q map[string]any) map[string]json.RawMessage {
		t.Helper()
		asked++
		id := "q" + strconv.Itoa(asked)
		q["id"] = id
		p.send(t, q)
		for {
			select {
			case m := <-p.messages:
				if value[string](m, "re") == id {
					return m
				}
			case <-time.After(12 * time.Second):
				t.Fatal("phone timed out")
			}
		}
	}
	box := value[string](ask(map[string]any{"t": "box.create", "key": "k1", "label": "work"}), "box")
	s.unit(box, "dead")
	r := ask(map[string]any{"t": "box.start", "box": box})
	if d := value[map[string]string](r, "detail"); value[string](r, "code") != "box_failed" || d["reason"] != "start_failed" || d["box"] != box {
		t.Fatal(mustJSON(r))
	}
	if r := ask(map[string]any{"t": "box.stop", "box": box}); value[string](r, "t") != "ok" {
		t.Fatal(mustJSON(r))
	}
	s.stop()
	if calls := s.calls(); !strings.Contains(calls, " start ") || !strings.Contains(calls, "noclip-box@"+box+".service") {
		t.Fatalf("calls: %q", calls)
	}
}

// A harness that isn't installed would keep the box from starting, so it isn't added.
func TestServeAddsHarness(t *testing.T) {
	s := newServe(t)
	s.up()
	p := s.phone(t)
	n := 0
	ask := func(m map[string]any) map[string]json.RawMessage {
		t.Helper()
		n++
		m["id"] = "r" + strconv.Itoa(n)
		p.send(t, m)
		for {
			select {
			case r := <-p.messages:
				if value[string](r, "re") == m["id"] {
					return r
				}
			case <-time.After(12 * time.Second):
				t.Fatal("phone timed out")
			}
		}
	}
	made := ask(map[string]any{"t": "box.create", "key": "k1", "label": "work"})
	id := value[string](made, "box")
	add := map[string]any{"t": "box.harnesses.add", "box": id, "harness": "claude"}
	if r := ask(add); value[string](r, "code") != "box_failed" || !strings.Contains(value[string](r, "msg"), "/.local/bin/claude: no such file") {
		t.Fatal(mustJSON(r))
	}
	putTestFile(t, s.root+"/home/.local/share/claude/versions/1.0", "")
	createCheck(t, os.Chmod(s.root+"/home/.local/share/claude/versions/1.0", 0700))
	createCheck(t, os.MkdirAll(s.root+"/home/.local/bin", 0700))
	createCheck(t, os.Symlink("../share/claude/versions/1.0", s.root+"/home/.local/bin/claude"))
	if r := ask(add); value[string](r, "t") != "ok" {
		t.Fatal(mustJSON(r))
	}
	// Repeating a saved request doesn't need the program on Host.
	createCheck(t, os.Remove(s.root+"/home/.local/bin/claude"))
	if r := ask(add); value[string](r, "t") != "ok" {
		t.Fatal(mustJSON(r))
	}
	_, snapshot := s.app(t)
	var listed []hub.Box
	createCheck(t, json.Unmarshal(snapshot["boxes"], &listed))
	if len(listed) != 1 || len(listed[0].Harnesses) != 0 || !slices.Equal(listed[0].AddedHarnesses, []string{"claude"}) {
		t.Fatalf("boxes: %s", snapshot["boxes"])
	}
	s.stop()
}
