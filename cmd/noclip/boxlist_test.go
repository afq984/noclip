package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/admin"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
)

// recordCutOff leaves the record of a creation that a hub never finished.
func recordCutOff(t *testing.T, db *store.Store) {
	t.Helper()
	_, err := db.DB.Exec(`INSERT INTO boxes(id,label,created_at,phase,home,config_home,data_home,runtime_dir,state_dir,
		create_device,create_key,create_label,create_harnesses)
		VALUES('b-1','one',1,'creating','/h','/c','/d','/r','/s','phone','k','one','["claude"]')`)
	createCheck(t, err)
}

var cutOff = hub.Box{Box: "b-1", Label: "one", Harnesses: []string{"claude"}, Phase: "creating", Reason: "incomplete"}

func listed(registry *state.Registry) string {
	b, _ := json.Marshal(registry.Catchup("", 0)[0].(state.Snapshot).Boxes)
	return string(b)
}

func TestShowBoxes(t *testing.T) {
	db, err := store.OpenWithBoxes(t.TempDir() + "/state")
	createCheck(t, err)
	defer db.Close()
	recordCutOff(t, db)
	want, _ := json.Marshal([]hub.Box{cutOff})
	for _, tc := range []struct {
		off  error
		says string
	}{
		{nil, ""},
		{errors.New("boxes can reach /x"), "boxes can reach /x"},
		// Why the tables couldn't be set up is for the log, not the app.
		{fmt.Errorf("%w: %w", errBoxRecords, errors.New("sql: no rows in result set")), errBoxRecords.Error()},
	} {
		registry := state.New(db)
		if got := showBoxes(t.Context(), db, registry, tc.off); got.Off != tc.says || listed(registry) != string(want) {
			t.Fatal(got.Off, listed(registry))
		}
	}
	// Records that can't be read are not the same as no boxes, and startup's reason comes first.
	createCheck(t, db.Close())
	if got := showBoxes(t.Context(), db, state.New(db), nil); got.Off != "the hub can't read its box records; its log says why" {
		t.Fatal(got.Off)
	}
	if got := showBoxes(t.Context(), db, state.New(db), errors.New("startup")); got.Off != "startup" {
		t.Fatal(got.Off)
	}
}

// A hub that never used boxes still says why none could run here, and stays as it was.
func TestStartupBoxesNeverUsed(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*hubServing)
	}{
		{"unix socket", "", func(*hubServing) {}},
		{"TCP", "unix: socket", func(h *hubServing) { h.Cfg.Listen = "127.0.0.1:8787" }},
		{"headless", "", func(h *hubServing) { h.Headless, h.Cfg.Listen = true, "127.0.0.1:8787" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			hubEnv(t, root, nil)
			h := defaultServing()
			h.State = root + "/state"
			tc.change(&h)
			used, off, err := startupBoxes(t.Context(), h)
			if used || err != nil || (off == nil) != (tc.want == "") || off != nil && !strings.Contains(off.Error(), tc.want) {
				t.Fatal(used, off, err)
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatal(entries, err)
			}
		})
	}
}

// What the app is told by `noclip serve` itself.
func TestServeTellsTheAppAboutBoxes(t *testing.T) {
	for _, tc := range []struct {
		name, off       string
		tcp, used, held bool
		reached         bool
	}{
		{name: "ordinary hub"},
		{name: "ordinary hub on TCP", tcp: true, off: "unix: socket"},
		// Nothing is installed yet, and no box may be made.
		{name: "ordinary hub whose boxes would reach a protected path", reached: true, off: "boxes can reach"},
		{name: "a host that used boxes", used: true},
		{name: "another hub holds the lock", used: true, held: true, off: "serving one hub"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServe(t)
			if tc.tcp {
				s.config("127.0.0.1:0")
			}
			if tc.used {
				db, err := store.OpenWithBoxes(s.root + "/state")
				createCheck(t, err)
				recordCutOff(t, db)
				createCheck(t, db.Close())
				s.publish("earlier", s.settings())
			}
			if tc.reached {
				s.env["GNUPGHOME"] = "/usr/share"
			}
			if tc.held {
				m, err := boxes.LockRuntime(s.root + "/run")
				createCheck(t, err)
				defer m.Close()
			}
			s.up()
			welcome, snapshot := s.app(t)
			var told struct {
				Harnesses []struct{ Kind string }
				Off       string
			}
			createCheck(t, json.Unmarshal(welcome["boxes"], &told))
			if len(told.Harnesses) != 2 || (told.Off == "") != (tc.off == "") || !strings.Contains(told.Off, tc.off) {
				t.Fatalf("welcome.boxes: %s", welcome["boxes"])
			}
			want := ""
			if tc.used {
				data, _ := json.Marshal([]hub.Box{cutOff})
				want = string(data)
				if !tc.held {
					s.locked(true)
				}
			}
			if string(snapshot["boxes"]) != want {
				t.Fatalf("boxes: %s", snapshot["boxes"])
			}
			s.stop()
			s.noUnitChanges()
			if !tc.used && s.boxTables() {
				t.Fatal("box tables installed")
			}
		})
	}
}

// With boxes off, the log names the units an earlier run left running.
func TestServeNamesRunningBoxes(t *testing.T) {
	s := newServe(t)
	s.config("127.0.0.1:0") // boxes need a unix: socket
	s.publish("earlier", s.settings())
	putTestFile(t, s.root+"/home/units/noclip-box@earlier.service", "running\n")
	s.up()
	s.named("systemctl --user stop noclip-box@earlier.service")
	s.noUnitChanges()
}

// Box records that can't be listed turn boxes off too.
func TestServeNamesRunningBoxesUnlisted(t *testing.T) {
	s := newServe(t)
	db, err := store.OpenWithBoxes(s.root + "/state")
	createCheck(t, err)
	recordCutOff(t, db)
	var page, size int64
	createCheck(t, db.DB.QueryRow("SELECT rootpage,(SELECT * FROM pragma_page_size) FROM sqlite_schema WHERE name='boxes'").Scan(&page, &size))
	createCheck(t, db.Close())
	// The box table's own page is damaged: the hub opens, and can't list boxes.
	file, err := os.OpenFile(s.root+"/state/hub.db", os.O_WRONLY, 0)
	createCheck(t, err)
	_, err = file.WriteAt(bytes.Repeat([]byte{0xff}, int(size)), (page-1)*size)
	createCheck(t, errors.Join(err, file.Close()))
	s.publish("earlier", s.settings())
	putTestFile(t, s.root+"/home/units/noclip-box@earlier.service", "running\n")
	s.up()
	s.named("systemctl --user stop noclip-box@earlier.service")
}

// A user manager that hangs delays neither the start nor the shutdown.
func TestServeHungUnitList(t *testing.T) {
	s := newServe(t)
	s.config("127.0.0.1:0") // boxes are off
	s.publish("earlier", s.settings())
	putTestFile(t, s.root+"/home/hang", "")
	began := time.Now()
	s.up()
	s.stop()
	if took := time.Since(began); took > 8*time.Second {
		t.Fatal("waited for the unit list:", took)
	}
}

// named stops the hub once it has listed the units, and requires its log to say want.
func (s *serveEnv) named(want string) {
	s.t.Helper()
	until := time.Now().Add(5 * time.Second)
	for !strings.Contains(s.calls(), " show ") && time.Now().Before(until) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond) // for the look at each unit, and the line
	if out := s.stop(); !strings.Contains(out, want) {
		s.t.Fatalf("want %q in:\n%s", want, out)
	}
}

// app is what the app is sent when it connects.
func (s *serveEnv) app(t *testing.T) (welcome, snapshot map[string]json.RawMessage) {
	t.Helper()
	p := s.phone(t)
	welcome, snapshot = p.last["welcome"], p.last["agents.snapshot"]
	p.c.CloseNow()
	return welcome, snapshot
}

// phone pairs an app with the running hub and connects it.
func (s *serveEnv) phone(t *testing.T) *phone {
	t.Helper()
	call := func(method string) map[string]any {
		data, err := admin.Call(t.Context(), s.env["XDG_RUNTIME_DIR"]+"/noclip/admin.sock", admin.Request{Method: method})
		createCheck(t, err)
		var out map[string]any
		createCheck(t, json.Unmarshal(data, &out))
		return out
	}
	// The web listens on a unix socket, or the TCP address doctor names.
	listen := call("doctor")["listen"].(string)
	network, address := "tcp", listen
	if path, ok := strings.CutPrefix(listen, "unix:"); ok {
		network, address = "unix", path
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	origin := defaults().PublicURL
	p := connectPhoneObserved(t, origin, origin, call("pair")["code"].(string), &http.Client{Transport: transport, Timeout: 4 * time.Second}, nil, nil)
	p.until(t, func() bool { return p.last["agents.snapshot"] != nil })
	return p
}
