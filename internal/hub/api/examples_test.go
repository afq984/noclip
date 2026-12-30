package api

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"github.com/afq984/noclip/internal/hub/notify"
	"github.com/afq984/noclip/internal/hub/sendq"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/webpush"
	"github.com/coder/websocket"
)

type recordedBox struct {
	Box, Label, Phase string
	Reason            string // closed: the record can't be read. exited: its last run was cut off
	Harnesses         []string
	PendingInstall    bool
}

// record writes a box as a hub would have left it behind, with the unit that
// goes with it.
func record(t *testing.T, f *apiFixture, h *boxHub, b recordedBox) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.s.Store.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	names, _ := json.Marshal(b.Harnesses)
	exec(`INSERT INTO boxes(id,label,created_at,phase,home,config_home,data_home,runtime_dir,state_dir,
		create_device,create_key,create_label,create_harnesses) VALUES(?,?,1,'creating',?,?,?,?,?,'phone',?,?,?)`,
		b.Box, b.Label, h.run, h.run, h.run, h.run, h.setup.Settings.State, b.Box, b.Label, string(names))
	if b.Phase == "creating" {
		return
	}
	saved := string(names)
	if b.Reason == "closed" {
		saved = "[1]" // not names
	}
	exec(`INSERT INTO box_settings VALUES(?,1,'program',?,'[]',?,'[]')`, b.Box, saved, h.setup.Settings.State)
	launched := b.Phase == "starting" || b.Phase == "running" || b.Phase == "stopping"
	exec(`UPDATE boxes SET desired_revision=1,launch_revision=CASE WHEN ? THEN 1 END,phase=? WHERE id=?`, launched, b.Phase, b.Box)
	instance := rand.Text()
	if b.Phase == "running" {
		exec(`INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at) VALUES(?,?,1,1,1)`, b.Box, instance)
	}
	if b.Reason == "exited" {
		exec(`INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at,retired_at,retired_reason)
			VALUES(?,?,1,1,1,2,'exited')`, b.Box, instance)
	}
	if !b.PendingInstall {
		want := h.setup.Settings
		want.Harnesses = b.Harnesses
		if err := publishSettings(h.run, b.Box, want); err != nil {
			t.Fatal(err)
		}
	}
	switch b.Phase {
	case "running":
		h.serve(b.Box, wire.Version, instance)
	case "starting", "stopping":
		h.units[b.Box] = &standIn{}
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

// boxHub stands in for serve's side of the box requests: a real manager over the
// fixture's store, with stand-ins for what would touch the host. fail names what
// goes wrong next.
type boxHub struct {
	t       *testing.T
	f       *apiFixture
	run     string
	setup   boxes.Setup
	mu      sync.Mutex
	manager *boxes.Manager
	fail    string
	units   map[string]*standIn // the units that are active, by box
	starts  int
	hold    func(op string) // holds up a unit's start or stop
}

// standIn is an active unit, and the box in it once it listens.
type standIn struct {
	mu       sync.Mutex
	listener net.Listener
	conns    []net.Conn
	stray    bool // not the hub's: it stays
	stopping bool // a stop that wasn't confirmed
}

// serve makes box id's unit active, with a box that answers.
func (h *boxHub) serve(id string, version int, instance string) {
	fd, err := launch.Listen(h.run, id)
	if err != nil {
		h.t.Error(err)
		return
	}
	file := os.NewFile(uintptr(fd), "box.sock")
	defer file.Close()
	l, err := net.FileListener(file)
	if err != nil {
		h.t.Error(err)
		return
	}
	u := &standIn{listener: l}
	h.units[id] = u
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			u.mu.Lock()
			u.conns = append(u.conns, c)
			u.mu.Unlock()
			go func() {
				defer c.Close()
				var hello wire.Hello
				err := wire.Write(c, wire.Hello{Version: version, Instance: instance})
				for err = errors.Join(err, wire.Read(c, &hello)); err == nil; {
					var q wire.Request
					if err = wire.Read(c, &q); err == nil {
						err = wire.Write(c, wire.Reply{Counter: 1})
					}
				}
			}()
		}
	}()
}

// end stops box id's unit. The caller holds h.mu.
func (h *boxHub) end(id string) {
	u := h.units[id]
	if u == nil {
		return
	}
	delete(h.units, id)
	if u.listener != nil {
		u.listener.Close()
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, c := range u.conns {
		c.Close()
	}
}

// asked marks what a request does. The manager's supervisor also looks at units,
// at any time, and mustn't take the failure meant for the next request.
type asked struct{}

// unit stands in for the user manager.
func (h *boxHub) unit(ctx context.Context, id, op string) (string, error) {
	h.mu.Lock()
	hold := h.hold
	h.mu.Unlock()
	if hold != nil && op != "show" {
		hold(op) // without the lock: what is held up holds nothing else up
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	switch op {
	case "show":
		fail := h.fail
		if ctx.Value(asked{}) == nil {
			fail = ""
		}
		if fail == "check_failed" {
			h.fail = ""
			return "", errors.New("Failed to connect to bus")
		}
		if fail == "unit_active" {
			h.fail = ""
			h.units[id] = &standIn{stray: true}
		}
		if h.units[id] != nil {
			return "unit of " + id, nil
		}
	case "start":
		h.starts++
		version := wire.Version
		switch h.fail {
		case "start_failed":
			h.fail = ""
			return "", errors.New("Job failed")
		case "start_unconfirmed", "silent": // silent has no time limit
			h.fail = ""
			h.units[id] = &standIn{}
			return "", nil
		case "incompatible":
			h.fail = ""
			version++
		}
		h.serve(id, version, rand.Text())
	case "stop":
		if u := h.units[id]; h.fail == "stop_unconfirmed" && u != nil {
			h.fail = ""
			u.stopping = true
			return "", errors.New("Job timed out")
		}
		h.end(id)
	}
	return "", nil
}

func newBoxHub(t *testing.T, f *apiFixture) *boxHub {
	t.Helper()
	run, err := os.MkdirTemp("/tmp", "api-box-") // a box's socket path has to be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	h := &boxHub{t: t, f: f, run: run, units: map[string]*standIn{}}
	h.setup = boxes.Setup{Home: run, ConfigHome: run, DataHome: run, RuntimeDir: run,
		Settings: launch.Settings{Program: "program", State: run + "/state", Picks: []string{}, Protect: []string{}}}
	h.setup.Ready = CheckNewBoxHarnesses
	h.setup.Prepare = func(context.Context, string, []string, boxes.SaveFolder) ([]string, error) {
		if h.take("incomplete") {
			return nil, errors.New("sql: database is locked")
		}
		return nil, nil
	}
	h.setup.Publish = func(id string, s launch.Settings, _ bool) error {
		if h.take("pending_install") {
			return errors.New("sql: database is locked")
		}
		return publishSettings(run, id, s)
	}
	h.setup.Republish = func(id string, s launch.Settings, _ boxes.SaveFolder) error {
		if h.take("pending_install") {
			return errors.New("sql: database is locked")
		}
		return publishSettings(run, id, s)
	}
	h.setup.Unit = h.unit
	t.Cleanup(func() {
		h.close()
		h.mu.Lock()
		defer h.mu.Unlock()
		for id := range h.units {
			h.end(id)
		}
	})
	return h
}

func publishSettings(configHome, id string, s launch.Settings) error {
	dir := filepath.Join(configHome, "noclip", "boxes")
	data, err := json.Marshal(s)
	if err = errors.Join(err, os.MkdirAll(dir, 0700)); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, id+".json"), data, 0600)
}

func (h *boxHub) take(failure string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fail != failure {
		return false
	}
	h.fail = ""
	return true
}

func (h *boxHub) create(ctx context.Context, q boxes.CreateRequest) (boxes.Creation, error) {
	if h.take("setup") {
		return boxes.Creation{}, NotSetUp("the runtime folder is in use")
	}
	m, err := h.on()
	if err != nil {
		return boxes.Creation{}, err
	}
	return m.Create(ctx, q, h.setup)
}

func (h *boxHub) start(ctx context.Context, q boxes.AgentStart) (boxes.StartedAgent, error) {
	m, err := h.on()
	if err != nil {
		return boxes.StartedAgent{}, err
	}
	return m.StartAgent(ctx, h.setup, q)
}

func (h *boxHub) stop(ctx context.Context, q boxes.AgentStop) error {
	m, err := h.on()
	if err != nil {
		return err
	}
	return m.StopAgent(ctx, q)
}

func (h *boxHub) resume(ctx context.Context, q boxes.AgentResume) (string, error) {
	m, err := h.on()
	if err != nil {
		return "", err
	}
	return m.ResumeAgent(ctx, boxes.Setup{}, q)
}

func (h *boxHub) on() (*boxes.Manager, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.manager != nil {
		return h.manager, nil
	}
	m, err := boxes.LockRuntime(h.run)
	if err == nil {
		err = m.Attach(h.f.s.Store)
		m.OnChange(h.f.s.State.Box)
		h.manager = m
	}
	return m, err
}

func (h *boxHub) power(ctx context.Context, id string, on bool) error {
	if h.take("setup") {
		return NotSetUp("the runtime folder is in use")
	}
	m, err := h.on()
	if err != nil {
		return err
	}
	s := h.setup
	if h.take("settings_changed") {
		s.Settings.Protect = []string{"/usr/share"} // every box reaches it
	}
	h.mu.Lock()
	if u := h.units[id]; on && u != nil && u.stopping {
		if h.fail == "stop_unconfirmed" {
			h.fail = ""
		} else {
			h.end(id) // the old run is gone by now
		}
	} else if on && u != nil && u.listener == nil && !u.stray && h.fail != "start_unconfirmed" {
		h.serve(id, wire.Version, rand.Text()) // the box comes up after all
	}
	wait := h.fail == "start_unconfirmed"
	h.mu.Unlock()
	if wait {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Second)
		defer cancel()
	}
	return m.SetRunning(context.WithValue(ctx, asked{}, true), id, s, on)
}

func (h *boxHub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.manager != nil {
		h.manager.Close()
		h.manager = nil
	}
}

// restarted is the hub started again on the same store.
func restarted(t *testing.T, f *apiFixture) *apiFixture {
	t.Helper()
	f.s.Close()
	f.http.Close()
	st := state.New(f.s.Store)
	q := sendq.New(f.s.Store, st, f.fake)
	t.Cleanup(q.Close)
	n := notify.New(f.s.Store, st, &webpush.Sender{Key: f.s.Auth.Secrets.VAPID, Subject: "mailto:op@example.com"})
	s := &Server{Auth: f.s.Auth, Store: f.s.Store, State: st, Queue: q, Limits: hub.DefaultSendLimits(), Notify: n, Coords: f.fake, PublicURL: f.s.PublicURL, Boxes: f.s.Boxes}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	t.Cleanup(s.Close)
	out := &apiFixture{s, server, f.device, f.key, f.fake}
	showRecorded(t, out)
	return out
}

type boxReply struct {
	Re     string `json:"re"`
	Code   string `json:"code,omitempty"`
	T      string `json:"t,omitempty"`
	Box    string `json:"box,omitempty"`
	Reason string `json:"reason,omitempty"`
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
			Replies        []boxReply
			Upserts        []string
			Restarted      []hub.Box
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
			boxHub := newBoxHub(t, f)
			for _, b := range e.Recorded {
				record(t, f, boxHub, b)
			}
			showRecorded(t, f)
			if !e.Unsupported {
				f.s.Boxes = &Boxes{Off: e.Off, Create: boxHub.create, Power: boxHub.power, Start: boxHub.start, Stop: boxHub.stop, Resume: boxHub.resume}
				f.s.Boxes.FileOut = new(boxes.Manager).ReadFile
				// No example asks for one; with these, welcome offers bind mounts.
				f.s.Boxes.Bind = func(context.Context, string, string, bool) (boxes.BindFolder, error) { return boxes.BindFolder{}, nil }
				f.s.Boxes.Unbind = func(context.Context, string, string) error { return nil }
			}
			tabletDevice, tabletKey := hubtest.Pair(t, f.s.Auth, "Tablet")

			var conns [2]*websocket.Conn // the phone's and the tablet's
			var upserts [2][]hub.Box
			var welcome, snapshot map[string]json.RawMessage
			// next reads one message, noting the boxes it tells of. The hub opens a
			// running box on its own time, which changes only its router.
			var said [2]map[string]string
			next := func(device int) map[string]json.RawMessage {
				m := read(t, conns[device])
				if get[string](m, "t") == "agents.delta" {
					for _, b := range get[[]hub.Box](m, "boxUpsert") {
						if now := b.Phase + " " + b.Reason; said[device][b.Box] != now {
							said[device][b.Box] = now
							upserts[device] = append(upserts[device], b)
						}
					}
				}
				return m
			}
			connect := func() {
				tablet := *f
				tablet.device, tablet.key = tabletDevice, tabletKey
				for i, as := range []*apiFixture{&tablet, f} { // the phone last: its answers are kept
					c, w := connectWelcome(t, as)
					conns[1-i] = c
					send(t, c, map[string]any{"t": "resume", "id": "r"})
					welcome, snapshot = w, read(t, c)
					said[1-i] = map[string]string{}
					for _, b := range get[[]hub.Box](snapshot, "boxes") {
						said[1-i][b.Box] = b.Phase + " " + b.Reason
					}
				}
			}
			// drain waits for everything said so far to reach both devices.
			drains := 0
			drain := func() {
				drains++
				last := fmt.Sprint("last-", drains)
				f.s.State.Box(hub.Box{Box: last, Harnesses: []string{}, Phase: "stopped"})
				for device := range conns {
					for !slices.ContainsFunc(upserts[device], func(b hub.Box) bool { return b.Box == last }) {
						next(device)
					}
					upserts[device] = slices.DeleteFunc(upserts[device], func(b hub.Box) bool { return b.Box == last })
				}
			}
			connect()
			want := e.Welcome
			if told, ok := want.(map[string]any); ok {
				told["harnesses"] = shared.Harnesses
				told["filesOut"] = true
				if told["off"] == nil {
					told["bindMounts"] = true
				}
				told["comments"] = map[string]any{"bytes": float64(boxes.CommentBytes), "count": float64(boxes.CommentCount), "selection": true}
			}
			same(t, "welcome.boxes", welcome["boxes"], want)
			same(t, "boxes", snapshot["boxes"], e.Boxes)
			replies := []boxReply{}
			var after []hub.Box // the list after the last restart
			for _, q := range e.Send {
				if failure, ok := q["fail"]; ok {
					boxHub.mu.Lock()
					boxHub.fail = failure.(string)
					boxHub.mu.Unlock()
					continue
				}
				if _, ok := q["restart"]; ok {
					drain()
					boxHub.close()
					f = restarted(t, f)
					boxHub.f = f
					connect()
					after = get[[]hub.Box](snapshot, "boxes")
					continue
				}
				device := 0
				if q["device"] == "tablet" {
					device = 1
					delete(q, "device")
				}
				send(t, conns[device], q)
				r := next(device)
				for get[string](r, "re") != q["id"] { // the hub's own messages
					r = next(device)
				}
				detail := get[map[string]string](r, "detail")
				answer := boxReply{Re: q["id"].(string), T: get[string](r, "t"), Box: cmp.Or(get[string](r, "box"), detail["box"]), Reason: detail["reason"]}
				if answer.T == "err" {
					answer.T, answer.Code = "", get[string](r, "code")
				}
				replies = append(replies, answer)
			}
			drain()

			// The hub's box names are random, so they are numbered as they appear.
			names := map[string]string{}
			name := func(id string) string {
				if id == "" || slices.ContainsFunc(e.Recorded, func(b recordedBox) bool { return b.Box == id }) {
					return id
				}
				if names[id] == "" {
					names[id] = fmt.Sprint("#", len(names)+1)
				}
				return names[id]
			}
			for device, told := range upserts {
				seen := []string{}
				for _, b := range told {
					seen = append(seen, strings.TrimSpace(name(b.Box)+" "+b.Phase+" "+b.Reason))
				}
				if !slices.Equal(seen, e.Upserts) {
					t.Errorf("device %d was told %q, want %q", device, seen, e.Upserts)
				}
			}
			for i := range replies {
				replies[i].Box = name(replies[i].Box)
			}
			if !slices.Equal(replies, e.Replies) {
				t.Errorf("replies: got %s, want %s", raw(replies), raw(e.Replies))
			}
			for i := range after {
				after[i].Box = name(after[i].Box)
			}
			if !reflect.DeepEqual(after, e.Restarted) {
				t.Errorf("after the restart: got %s, want %s", raw(after), raw(e.Restarted))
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

// connectWelcome is connect, returning the welcome.
func connectWelcome(t *testing.T, f *apiFixture) (*websocket.Conn, map[string]json.RawMessage) {
	t.Helper()
	c := dialFixture(t, f, websocket.CompressionDisabled)
	sig := signFixtureHello(t, f, read(t, c))
	send(t, c, map[string]any{"t": "auth", "proto": 3, "device": f.device.ID, "sig": sig})
	return c, read(t, c)
}
