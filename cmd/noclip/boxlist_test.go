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
	"sync/atomic"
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

// recordAgent leaves box b-1 the record of an agent whose start had no answer.
func recordAgent(t *testing.T, db *store.Store, phase string) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO box_settings VALUES('b-1',1,'program','["codex"]','[]','/s','[]')`,
		`UPDATE boxes SET desired_revision=1,launch_revision=CASE WHEN '` + phase + `'='running' THEN 1 END,phase='` + phase + `' WHERE id='b-1'`,
		// A stopped box's instance is over.
		`INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at,retired_at,retired_reason)
			VALUES('b-1','i',1,1,1,iif('` + phase + `'='stopped',1,NULL),iif('` + phase + `'='stopped','gone',NULL))`,
		`INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision)
			VALUES('b-1','i',1,'j-1','agent','device','k','a-1','codex',1)`,
		`INSERT INTO box_drivers(box,agent,job,harness,disposition) VALUES('b-1','a-1','j-1','codex',iif('` + phase + `'='stopped','ended','starting'))`,
	} {
		_, err := db.DB.Exec(q)
		createCheck(t, err)
	}
}

// listedAgents is each box agent the app is told of: its name, state and staleness.
func listedAgents(agents []hub.Agent) string {
	var out []string
	for _, a := range agents {
		if a.Box != nil {
			out = append(out, fmt.Sprint(a.M, " ", a.Term, " ", a.Driver.State, " ", a.Stale))
		}
	}
	return strings.Join(out, ", ")
}

// A box's agents are listed with it at the start, and read again when it changes.
func TestBoxAgentsFollowTheBox(t *testing.T) {
	db, err := store.OpenWithBoxes(t.TempDir() + "/state")
	createCheck(t, err)
	defer db.Close()
	recordCutOff(t, db)
	recordAgent(t, db, "running")
	registry := state.New(db)
	showBoxes(t.Context(), db, registry, nil, false)
	if got := listedAgents(registry.All()); got != "box:b-1 a-1 starting true" { // the hub is still recovering it
		t.Fatal(got)
	}
	_, err = db.DB.Exec("UPDATE box_drivers SET disposition='unknown'")
	createCheck(t, err)
	// The hub doesn't know since when, so it says nothing: no "working for 0 s".
	if data, _ := json.Marshal(registry.All()); strings.Contains(string(data), `"since"`) || strings.Contains(string(data), `"asOf"`) {
		t.Fatal(string(data))
	}
	changed := cutOff
	changed.Phase, changed.Reason = "running", ""
	tell, _ := tellBox(db, registry)
	tell(changed)
	if got := listedAgents(registry.All()); got != "box:b-1 a-1 unconfirmed false" {
		t.Fatal(got)
	}
	// The box stops and the agent's record can't be read: the app keeps what it
	// had, as stale, and the damage is logged once.
	for _, q := range []string{"PRAGMA foreign_keys=OFF", "DELETE FROM box_starts"} {
		_, err = db.DB.Exec(q)
		createCheck(t, err)
	}
	log, err := os.CreateTemp(t.TempDir(), "stderr")
	createCheck(t, err)
	stderr := os.Stderr
	os.Stderr = log
	defer func() { os.Stderr = stderr }()
	changed.Phase = "stopped"
	tell(changed)
	tell(changed)
	os.Stderr = stderr
	if got := listedAgents(registry.All()); got != "box:b-1 a-1 unconfirmed true" {
		t.Fatal(got)
	}
	said, err := os.ReadFile(log.Name())
	createCheck(t, err)
	if strings.Count(string(said), "can't be read") != 1 {
		t.Fatal(string(said))
	}
}

var cutOff = hub.Box{Box: "b-1", Label: "one", Harnesses: []string{"claude"}, Phase: "creating", Reason: "incomplete",
	BindMounts: []hub.BindMount{}}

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
	// A damaged list of models costs only the choice of one.
	_, err = db.DB.Exec("INSERT INTO agent_models(box,agent,job,list,model,effort,since,due,message) VALUES('b-1','a','j','[{','','',0,0,0)")
	createCheck(t, err)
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
		if got := showBoxes(t.Context(), db, registry, tc.off, false); got.Off != tc.says || listed(registry) != string(want) {
			t.Fatal(got.Off, listed(registry))
		}
	}
	// Records that can't be read are not the same as no boxes, and startup's reason comes first.
	createCheck(t, db.Close())
	if got := showBoxes(t.Context(), db, state.New(db), nil, false); got.Off != "the hub can't read its box records; its log says why" {
		t.Fatal(got.Off)
	}
	if got := showBoxes(t.Context(), db, state.New(db), errors.New("startup"), false); got.Off != "startup" {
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
		reached, agent  bool
	}{
		{name: "ordinary hub"},
		{name: "ordinary hub on TCP", tcp: true, off: "unix: socket"},
		// Nothing is installed yet, and no box may be made.
		{name: "ordinary hub whose boxes would reach a protected path", reached: true, off: "boxes can reach"},
		{name: "a host that used boxes", used: true},
		{name: "a box with an agent", used: true, agent: true},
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
				if tc.agent {
					recordAgent(t, db, "stopped")
				}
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
			if len(told.Harnesses) != len(boxes.Harnesses()) || (told.Off == "") != (tc.off == "") || !strings.Contains(told.Off, tc.off) {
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
			if tc.agent {
				var agents []hub.Agent
				createCheck(t, json.Unmarshal(snapshot["agents"], &agents))
				if got := listedAgents(agents); got != "box:b-1 a-1 failed false" {
					t.Fatalf("agents: %q, boxes: %s", got, snapshot["boxes"])
				}
				// Only a terminal's Codex has a mode to report.
				modes, err := admin.Call(t.Context(), s.env["XDG_RUNTIME_DIR"]+"/noclip/admin.sock", admin.Request{Method: "integrations.codex_modes"})
				if err != nil || string(modes) != "[]" {
					t.Fatal(string(modes), err)
				}
			} else if string(snapshot["boxes"]) != want {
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

// The live loop doesn't wait for a reading, and any number of changes while one
// runs make one more.
func TestLaterReads(t *testing.T) {
	reading, release := make(chan string), make(chan struct{})
	changed := later(func(box string) {
		reading <- box
		<-release
	})
	ask := func(box string) { changed(boxes.AgentRun{Box: box, Agent: "a-1"}) }
	next := func() string {
		t.Helper()
		select {
		case box := <-reading:
			return box
		case <-time.After(5 * time.Second):
			t.Fatal("nothing was read")
			return ""
		}
	}
	ask("b-1")
	first := next()
	for range 100 {
		ask("b-1")
	}
	ask("b-2") // another box doesn't wait for this one
	second := next()
	release <- struct{}{}
	release <- struct{}{}
	third := next()
	release <- struct{}{}
	if first != "b-1" || second != "b-2" || third != "b-1" {
		t.Fatal(first, second, third)
	}
	select {
	case box := <-reading:
		t.Fatal("read again", box)
	case <-time.After(3 * readPause):
	}

	// An agent that renames in a loop is read a few times, not at its pace, and
	// its last change too.
	var asked, read, readings atomic.Int64
	loop := later(func(string) { read.Store(asked.Load()); readings.Add(1) })
	begun := time.Now()
	for time.Since(begun) < 5*readPause {
		asked.Add(1)
		loop(boxes.AgentRun{Box: "b-3"})
		time.Sleep(time.Millisecond)
	}
	for end := time.Now().Add(5 * time.Second); read.Load() != asked.Load(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the last change wasn't read:", read.Load(), asked.Load())
		}
	}
	if most := int64(time.Since(begun)/readPause) + 2; readings.Load() > most {
		t.Fatal(readings.Load(), "readings, want at most", most)
	}
}
