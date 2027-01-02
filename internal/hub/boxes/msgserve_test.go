package boxes

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/msgwire"
)

// talkers is a fleet whose agents can message each other: on the host, and in
// the box made. The stand-in for Claude Code answers the Initialize, leaves its
// environment in a file and reads what it is sent.
type talkers struct {
	*fleet
	made, said string
}

func newTalkers(t *testing.T) *talkers {
	t.Helper()
	old := listAge
	t.Cleanup(func() { listAge = old })
	listAge = 0 // the user's own changes show at once; TestMessageListReading has the rest
	f := &talkers{fleet: hostFleet(t), said: t.TempDir()}
	f.s.RunKey = []byte("key")
	f.s.Shown = func(box string) []hub.Agent {
		all, bad, err := Agents(t.Context(), f.db, box, untold)
		if errors.Join(bad, err) != nil {
			t.Error(bad, err)
		}
		return all
	}
	f.s.Host.RunKey, f.s.Host.Shown = f.s.RunKey, f.s.Shown
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\n/usr/bin/env >"+f.said+"/$$.tmp; /bin/mv "+f.said+"/$$.tmp "+f.said+"/$$.env\n"+
		"set -- "+f.said+"\nexport PATH=/usr/bin:/bin\n"+answers+"while read -r line; do :; done\n"), 0700))
	q := creation()
	q.Key, q.Harnesses = "Claude-1", []string{"claude"}
	made, err := f.m.Create(t.Context(), q, f.s)
	check(t, err)
	f.made, f.ids = made.ID, append(f.ids, made.ID)
	for _, id := range []string{launch.HostID, f.made} { // the launcher makes them
		check(t, os.MkdirAll(filepath.Join(f.s.Settings.State, "boxes", id), 0700))
		check(t, f.m.SetRunning(t.Context(), id, f.s, true))
		f.opened(t, id)
	}
	_, err = f.db.DB.Exec(`INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES('dev_phone','d',x'00','a',1,1)`)
	check(t, err)
	return f
}

func (f *talkers) up(t *testing.T, box, agent string) StartedAgent {
	t.Helper()
	until(t, "a start", func() bool { return f.run(t, box, agent) == "ready open - kept live" })
	got := StartedAgent{Agent: agent}
	check(t, f.db.DB.QueryRow("SELECT job FROM box_drivers WHERE box=? AND agent=?", box, agent).Scan(&got.Run))
	return got
}

// owner is a new agent that the user started.
func (f *talkers) owner(t *testing.T, box, name string) StartedAgent {
	t.Helper()
	got, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "own" + name, Box: box, Harness: "claude", Folder: "/tmp", Name: name})
	check(t, err)
	return f.up(t, box, got.Agent)
}

// ask sends one request as it is, and gives the zero answer if there is none.
func (f *talkers) ask(t *testing.T, box string, line []byte) (a msgwire.Answer) {
	t.Helper()
	dir, err := os.Open(filepath.Join(f.s.Settings.State, "boxes", box))
	check(t, err)
	defer dir.Close()
	var c net.Conn
	until(t, "the socket", func() bool {
		c, err = net.Dial("unix", fmt.Sprintf("/proc/self/fd/%d/msg.sock", dir.Fd()))
		return err == nil
	})
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	c.Write(line)
	c.(*net.UnixConn).CloseWrite()
	if got, _ := bufio.NewReader(c).ReadBytes('\n'); len(got) > 0 {
		check(t, json.Unmarshal(got, &a))
	}
	return a
}

func (f *talkers) request(t *testing.T, box string, who StartedAgent, q msgwire.Request) msgwire.Answer {
	t.Helper()
	if q.V == 0 {
		q.V = msgwire.Version
		if q.Op == "start" && q.Effort != "" {
			q.V = msgwire.EffortVersion
		}
	}
	if q.Token == "" {
		q.Token = RunToken(f.s.RunKey, who.Run)
	}
	line, err := json.Marshal(q)
	check(t, err)
	return f.ask(t, box, append(line, '\n'))
}

// stop ends a host agent's run, and resume gives it the next.
func (f *talkers) stop(t *testing.T, who StartedAgent) {
	t.Helper()
	check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "dev_phone", Key: who.Run, Box: launch.HostID, Agent: who.Agent, Run: who.Run}))
	until(t, "an ended run", func() bool { return strings.HasSuffix(f.run(t, launch.HostID, who.Agent), " ended") })
}

func (f *talkers) resume(t *testing.T, who StartedAgent) StartedAgent {
	t.Helper()
	run, err := f.m.ResumeAgent(t.Context(), f.s, AgentResume{Device: "dev_phone", Key: who.Run, Box: launch.HostID, Agent: who.Agent, Run: who.Run})
	check(t, err)
	until(t, "a new run", func() bool {
		a, err := readAgent(t.Context(), f.db, launch.HostID, who.Agent)
		return err == nil && a.Driver.Run == run && a.Driver.State == "live"
	})
	return StartedAgent{who.Agent, run}
}

// A token is good on its own box's socket, for the run its agent has now.
func TestMessageToken(t *testing.T) {
	f := newTalkers(t)
	host, boxed := f.owner(t, launch.HostID, "host"), f.owner(t, f.made, "boxed")
	know := func(box string, who StartedAgent, token string, known bool) {
		t.Helper()
		if a := f.request(t, box, who, msgwire.Request{Op: "list", Token: token}); a.OK != known || !known && a.Error != msgwire.BadToken {
			t.Fatal(a)
		}
	}
	know(launch.HostID, host, "", true)
	know(f.made, boxed, "", true)
	know(f.made, host, "", false)
	know(launch.HostID, boxed, "", false)
	for _, token := range []string{"x", host.Run, RunToken([]byte("other"), host.Run), RunToken(f.s.RunKey, "j-none")} {
		know(launch.HostID, host, token, false)
	}

	// A resumed agent has a new token, and the old run's is worth nothing.
	f.stop(t, host)
	know(launch.HostID, host, "", false)
	again := f.resume(t, host)
	know(launch.HostID, host, "", false)
	know(launch.HostID, again, "", true)
}

// Only a whole line is a request.
func TestMessageLines(t *testing.T) {
	f := newTalkers(t)
	boss := f.owner(t, launch.HostID, "boss")
	good := `{"v":1,"op":"list","token":"` + RunToken(f.s.RunKey, boss.Run) + `"}`
	for line, want := range map[string]string{
		"": "", good: "", "{}\n": "bad_request", "no\n": "bad_request", strings.Replace(good, `"v":1`, `"v":2`, 1) + "\n": "bad_request",
		strings.Replace(good, "list", "stop", 1) + "\n": "bad_request", good + strings.Repeat(" ", msgwire.MaxRequest) + "\n": "bad_request",
	} {
		if a := f.ask(t, launch.HostID, []byte(line)); a.OK || a.Error != want {
			t.Errorf("%.80q: %v", line, a)
		}
	}
	if a := f.ask(t, launch.HostID, []byte(good+"\n"+good+"\n")); !a.OK {
		t.Error(a)
	}
}

// Clients that say nothing don't keep others from an answer for long, nor the
// hub from ending.
func TestMessagesSilent(t *testing.T) {
	life := msgLife
	msgLife = 2 * time.Second
	f := newTalkers(t)
	t.Cleanup(func() { f.m.Close(); msgLife = life })
	boss := f.owner(t, launch.HostID, "boss")
	dir, err := os.Open(filepath.Join(f.s.Settings.State, "boxes/host"))
	check(t, err)
	defer dir.Close()
	silent := func() {
		for range 2 * msgCalls {
			c, err := net.Dial("unix", fmt.Sprintf("/proc/self/fd/%d/msg.sock", dir.Fd()))
			check(t, err)
			t.Cleanup(func() { c.Close() })
		}
	}
	silent()
	if a := f.request(t, launch.HostID, boss, msgwire.Request{Op: "list"}); !a.OK {
		t.Fatal(a)
	}
	silent()
	f.hub(t) // it fails if a call is left behind, as one that waits out msgLife is
}

// A list fits its answer, whatever the names are, and leaves out the oldest.
func TestMessageListSize(t *testing.T) {
	x := &msgServer{box: "host"}
	const n = msgListed + 7
	x.s.Shown = func(string) (all []hub.Agent) {
		for i := range n {
			all = append(all, hub.Agent{Term: fmt.Sprintf("a-%012x-00000000", i), Name: strings.Repeat("<", msgwire.MaxName),
				Kind: "claude", Model: "Big 1.0", Effort: "high", StartedBy: "a-boss",
				Since: 1 << 52, Status: "blocked", Driver: &hub.Driver{State: "live"}},
				hub.Agent{Term: fmt.Sprintf("a-%012x-11111111", i), Driver: &hub.Driver{State: "live"}})
		}
		return all
	}
	a := x.list(asker{agent: "a-boss"})
	out, err := json.Marshal(a)
	check(t, err)
	if len(a.Agents) != msgListed || a.More != 7 || a.Agents[0].Agent != fmt.Sprintf("a-%012x-00000000", n-1) ||
		a.Agents[0].Harness != "claude" || a.Agents[0].Model != "Big 1.0" || a.Agents[0].Effort != "high" || len(out) >= msgwire.MaxAnswer {
		t.Fatal(len(a.Agents), a.More, a.Agents[0], len(out))
	}
	for want, g := range map[string]hub.Agent{
		"starting": {Driver: &hub.Driver{State: "initializing"}}, "working": {Status: "working", Driver: &hub.Driver{State: "live"}},
		"unknown": {Status: "working", Stale: true, Driver: &hub.Driver{State: "live"}}, "stopping": {Driver: &hub.Driver{State: "stopping"}},
		"exited": {Status: "unknown", Driver: &hub.Driver{State: "stopped"}}, "failed": {Driver: &hub.Driver{State: "failed"}},
	} {
		if got := listedState(g); got != want {
			t.Error(got, want)
		}
	}
	if got := listedState(hub.Agent{Driver: &hub.Driver{State: "unconfirmed"}}); got != "unknown" {
		t.Error(got)
	}
}

// Even with 400 quote-heavy rows whose combined JSON would exceed MaxAnswer,
// list bounds the encoded reply, drops the oldest rows (never skipping a newer
// overflowing row to include an older smaller one), and counts all omitted rows
// in More.
func TestMessageListMaxAnswer(t *testing.T) {
	x := &msgServer{box: "host"}
	const heavy = msgListed
	quote128 := strings.Repeat(`"`, 128)
	name64 := strings.Repeat("n", msgwire.MaxName)
	x.s.Shown = func(string) (all []hub.Agent) {
		// Oldest row is tiny; it must still be dropped once a newer heavy row overflows.
		all = append(all, hub.Agent{
			Term: "a-000000000000-00000000", Name: "tiny", Kind: "codex",
			Model: "m", StartedBy: "a-boss", Status: "idle", Driver: &hub.Driver{State: "live"},
		})
		for i := 1; i <= heavy; i++ {
			all = append(all, hub.Agent{
				Term: fmt.Sprintf("a-%012x-00000000", i), Name: name64, Kind: "codex",
				Model: quote128, Effort: quote128, StartedBy: "a-boss",
				Since: 1 << 52, Status: "working", Driver: &hub.Driver{State: "live"},
			})
		}
		return all
	}
	a := x.list(asker{agent: "a-boss"})
	out, err := marshalWire(a)
	check(t, err)
	if len(out) > msgwire.MaxAnswer {
		t.Fatalf("encoded list is %d bytes, exceeds MaxAnswer (%d)", len(out), msgwire.MaxAnswer)
	}
	if len(a.Agents) >= heavy || a.More <= 1 || len(a.Agents)+a.More != heavy+1 {
		t.Fatalf("got %d agents, more=%d (total %d)", len(a.Agents), a.More, heavy+1)
	}
	if a.Agents[0].Agent != fmt.Sprintf("a-%012x-00000000", heavy) {
		t.Errorf("first row is %s, want newest", a.Agents[0].Agent)
	}
	for _, g := range a.Agents {
		if g.Agent == "a-000000000000-00000000" {
			t.Error("included older tiny row after dropping newer heavy rows")
		}
	}
	var decoded msgwire.Answer
	check(t, json.Unmarshal(out, &decoded))
	if !decoded.OK || len(decoded.Agents) != len(a.Agents) || decoded.More != a.More {
		t.Fatalf("round-trip mismatch: %+v", decoded)
	}
}

// Effort-bearing starts require protocol version 2; version 1 rejects Effort and
// version 2 rejects requests without Effort.
func TestMessageEffortVersion(t *testing.T) {
	f := newTalkers(t)
	boss := f.owner(t, launch.HostID, "boss")
	f.exec(t, `INSERT INTO harness_lists VALUES('claude','[{"value":"big","efforts":["high"]}]',0)`)
	before := f.saved(t)
	for name, q := range map[string]msgwire.Request{
		"v1 with effort":          {V: msgwire.Version, Op: "start", Key: "k1", Name: "x", Model: "big", Effort: "high", Text: "go"},
		"v2 without effort":       {V: msgwire.EffortVersion, Op: "start", Key: "k2", Name: "x", Model: "big", Text: "go"},
		"v2 on non-start with ef": {V: msgwire.EffortVersion, Op: "send", Key: "k3", To: "starter", Effort: "high", Text: "go"},
		"v3 with effort":          {V: 3, Op: "start", Key: "k4", Name: "x", Model: "big", Effort: "high", Text: "go"},
	} {
		if a := f.request(t, launch.HostID, boss, q); a.OK || a.Error != "bad_request" {
			t.Errorf("%s: %+v", name, a)
		}
	}
	if got := f.saved(t); got != before {
		t.Fatalf("bad versions saved state: %s vs %s", got, before)
	}
	if a := f.request(t, launch.HostID, boss, msgwire.Request{V: msgwire.EffortVersion, Op: "start", Key: "k5", Name: "ok", Model: "big", Effort: "high", Text: "go"}); !a.OK {
		t.Fatalf("v2 with effort: %+v", a)
	}
}

// Whatever the box put in the socket's place, the hub touches nothing outside
// the box's folder. It listens there, or says that it can't.
func TestListenMessages(t *testing.T) {
	state := t.TempDir()
	outside := filepath.Join(state, "outside")
	check(t, os.WriteFile(outside, []byte("mine"), 0600))
	n := 0
	for name, c := range map[string]struct {
		put     func(place string) error
		refused bool
	}{
		"nothing":           {func(string) error { return nil }, false},
		"a file":            {func(p string) error { return os.WriteFile(p, nil, 0600) }, false},
		"a link to a file":  {func(p string) error { return os.Symlink(outside, p) }, false},
		"a link to nowhere": {func(p string) error { return os.Symlink(outside+"-new", p) }, false},
		"a hard link":       {func(p string) error { return os.Link(outside, p) }, false},
		"a folder":          {func(p string) error { return os.Mkdir(p, 0700) }, true},
		"an open folder":    {func(p string) error { return os.Chmod(filepath.Dir(p), 0755) }, true},
		"a link as folder": {func(p string) error {
			return errors.Join(os.Remove(filepath.Dir(p)), os.Symlink(state, filepath.Dir(p)))
		}, true},
	} {
		n++
		box := fmt.Sprint("b-", n)
		folder := filepath.Join(state, "boxes", box)
		check(t, os.MkdirAll(folder, 0700))
		check(t, c.put(filepath.Join(folder, "msg.sock")))
		for range 2 { // the second finds what the first left
			l, err := ListenMessages(state, box)
			if (err != nil) != c.refused {
				t.Fatal(name, err)
			}
			if err != nil {
				continue
			}
			t.Chdir(folder)
			c, err := net.Dial("unix", "msg.sock")
			check(t, err)
			c.Close()
			check(t, l.Close())
			if _, err := os.Lstat("msg.sock"); err != nil {
				t.Fatal(name, "the socket was removed by its name")
			}
		}
		left, err := os.ReadDir(state)
		check(t, err)
		if b, err := os.ReadFile(outside); err != nil || string(b) != "mine" || len(left) != 2 {
			t.Fatal(name, string(b), err, left)
		}
	}

	// Closing it removes nothing by its name, whatever that leads to by then.
	check(t, os.Mkdir(filepath.Join(state, "boxes/b-last"), 0700))
	l, err := ListenMessages(state, "b-last")
	check(t, err)
	other := t.TempDir()
	check(t, os.WriteFile(filepath.Join(other, "msg.sock"), nil, 0600))
	number := filepath.Dir(l.Addr().String())
	for n := 0; ; n++ {
		d, err := os.Open(other)
		check(t, err)
		defer d.Close()
		if to, err := os.Readlink(number); err == nil && to == other {
			break
		} else if n == 100 {
			t.Fatal(number, to, err)
		}
	}
	check(t, l.Close())
	if _, err := os.Lstat(filepath.Join(other, "msg.sock")); err != nil {
		t.Fatal(err)
	}
}

// A box that closes takes its socket along, and has it again when it opens.
func TestMessagesClosedBox(t *testing.T) {
	f := newTalkers(t)
	boss := f.owner(t, launch.HostID, "boss")
	t.Chdir(filepath.Join(f.s.Settings.State, "boxes/host"))
	reached := func() bool {
		c, err := net.Dial("unix", "msg.sock")
		if err == nil {
			c.Close()
		}
		return err == nil
	}
	until(t, "the socket", reached)
	check(t, f.m.SetRunning(t.Context(), launch.HostID, f.s, false))
	until(t, "no socket", func() bool { return !reached() })
	check(t, f.m.SetRunning(t.Context(), launch.HostID, f.s, true))
	f.opened(t, launch.HostID)
	if a := f.request(t, launch.HostID, f.resume(t, boss), msgwire.Request{Op: "list"}); !a.OK {
		t.Fatal(a)
	}
}

// The box changes what stands at the socket's name as fast as it can while the
// hub removes, binds and listens. Nothing outside its folder changes.
func TestListenMessagesRace(t *testing.T) {
	state := t.TempDir()
	folder, other, outside := filepath.Join(state, "boxes/b-1"), filepath.Join(state, "boxes/b-2"), filepath.Join(state, "outside")
	check(t, errors.Join(os.MkdirAll(folder, 0700), os.MkdirAll(other, 0700), os.WriteFile(outside, []byte("mine"), 0640)))
	place := filepath.Join(folder, "msg.sock")
	around := func() string {
		var all strings.Builder
		check(t, filepath.WalkDir(state, func(p string, d os.DirEntry, err error) error {
			if p == folder {
				return filepath.SkipDir
			}
			if err != nil {
				return err
			}
			i, err := d.Info()
			if err == nil {
				fmt.Fprintln(&all, p, i.Mode(), i.Size())
			}
			return err
		}))
		text, err := os.ReadFile(outside)
		check(t, err)
		return all.String() + string(text)
	}
	was := around()
	for what, put := range map[string]func(p string) error{
		"link to a file":               func(p string) error { return os.Symlink(outside, p) },
		"link to nowhere":              func(p string) error { return os.Symlink(outside+"-new", p) },
		"link to another box's":        func(p string) error { return os.Symlink(other+"/msg.sock", p) },
		"link to another box's folder": func(p string) error { return os.Symlink(other, p) },
		"hard link":                    func(p string) error { return os.Link(outside, p) },
		"folder":                       func(p string) error { return os.Mkdir(p, 0700) },
		"file":                         func(p string) error { return os.WriteFile(p, []byte("x"), 0600) },
	} {
		var stop atomic.Bool
		var box sync.WaitGroup
		for i := range 3 {
			box.Go(func() {
				mine := filepath.Join(folder, fmt.Sprint("p", i))
				for !stop.Load() {
					os.Remove(mine)
					if put(mine) == nil {
						os.Rename(mine, place)
					}
					os.Remove(place)
				}
			})
		}
		listened, refused := 0, 0
		for range 2000 {
			if l, err := ListenMessages(state, "b-1"); err != nil {
				refused++
			} else {
				listened++
				l.Close()
			}
		}
		stop.Store(true)
		box.Wait()
		if now := around(); now != was {
			t.Fatalf("%s: outside is now\n%s\nand was\n%s", what, now, was)
		}
		if listened == 0 || refused == 0 {
			t.Errorf("%s: no race, %d listened and %d refused", what, listened, refused)
		}
	}
}

// An agent that asks for its list without pause reads the app's once in a while.
func TestMessageListReading(t *testing.T) {
	old := listAge
	t.Cleanup(func() { listAge = old })
	listAge = time.Hour
	reads := 0
	x := &msgServer{box: "host"}
	x.s.Shown = func(string) []hub.Agent { reads++; return nil }
	x.list(asker{})
	x.list(asker{})
	x.changed() // as after a start or a rename
	x.list(asker{})
	x.list(asker{})
	if reads != 2 {
		t.Fatal(reads, "readings")
	}
	listAge = 0
	x.list(asker{})
	if reads != 3 {
		t.Fatal("an old reading answered")
	}
}

// models returns the harnesses available to the asking agent in its box and their
// saved model lists, efforts and default effort from harness_lists.
func TestMessageModels(t *testing.T) {
	withCodex(t)
	f := newTalkers(t)
	host, boxed := f.owner(t, launch.HostID, "host"), f.owner(t, f.made, "boxed")
	f.exec(t, `INSERT INTO harness_lists VALUES
		('claude','[{"value":"default","name":"Default","description":"Recommended","efforts":["low","high"]},{"value":"small","name":"Small"}]',1),
		('codex','[{"value":"vast-3","name":"Vast 3.0","description":"Hard work","efforts":["low","high"],"usual":"low"}]',1)`)

	// Host offers claude, codex and agy; agy has no saved list yet and gets models: [].
	a := f.request(t, launch.HostID, host, msgwire.Request{Op: "models"})
	if !a.OK || len(a.Harnesses) != 3 {
		t.Fatalf("host models: %+v", a)
	}
	if h := a.Harnesses[0]; h.Harness != "claude" || h.Name != "Claude Code" || len(h.Models) != 2 ||
		h.Models[0].Value != "default" || h.Models[0].Name != "Default" || h.Models[0].Description != "Recommended" ||
		len(h.Models[0].Efforts) != 2 || h.Models[0].DefaultEffort != "" {
		t.Errorf("claude harness: %+v", h)
	}
	if h := a.Harnesses[1]; h.Harness != "codex" || h.Name != "Codex" || len(h.Models) != 1 ||
		h.Models[0].Value != "vast-3" || h.Models[0].DefaultEffort != "low" {
		t.Errorf("codex harness: %+v", h)
	}
	if h := a.Harnesses[2]; h.Harness != "agy" || h.Name != "Antigravity" || h.Models == nil || len(h.Models) != 0 {
		t.Errorf("agy harness: %+v", h)
	}

	// A container box with only claude enabled only reports claude, even though codex has a saved list.
	a = f.request(t, f.made, boxed, msgwire.Request{Op: "models"})
	if !a.OK || len(a.Harnesses) != 1 || a.Harnesses[0].Harness != "claude" || len(a.Harnesses[0].Models) != 2 {
		t.Fatalf("box models: %+v", a)
	}

	// A caller whose mode is unknown to this hub can start no harness.
	f.exec(t, "UPDATE box_starts SET mode='stricter' WHERE agent=?", boxed.Agent)
	a = f.request(t, f.made, boxed, msgwire.Request{Op: "models"})
	if !a.OK || len(a.Harnesses) != 0 {
		t.Fatalf("restricted caller models: %+v", a)
	}

	// A caller in the known restricted Antigravity mode (agyAsks = "default") can start no harness.
	f.hasAgy(t)
	agyDir := t.TempDir()
	check(t, os.WriteFile(agyDir+"/session", []byte(thread1), 0600))
	startedAgy, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: "agy-models", Box: launch.HostID, Harness: "agy", Folder: agyDir, Name: "agy-one"})
	check(t, err)
	f.ready(t, launch.HostID, startedAgy.Agent)
	f.exec(t, "UPDATE agent_starts SET mode=? WHERE box=? AND job=?", agyAsks, launch.HostID, startedAgy.Run)
	a = f.request(t, launch.HostID, startedAgy, msgwire.Request{Op: "models"})
	if !a.OK || len(a.Harnesses) != 0 {
		t.Fatalf("restricted agyAsks caller models: %+v", a)
	}
}

// Verify noclip-api models --json serves 60 realistic models with efforts and labels
// cleanly over the message socket and stays well inside msgwire.MaxAnswer (256 KiB),
// including when four harnesses each fill the 24 KiB harness_lists budget.
func TestMessageModelsSixtyBudget(t *testing.T) {
	withCodex(t)
	f := newTalkers(t)
	host := f.owner(t, launch.HostID, "host")

	sixty := syntheticModels(60, 80)
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return errors.Join(
			saveOffered(t.Context(), c, "claude", syntheticModels(6, 60), true),
			saveOffered(t.Context(), c, "codex", syntheticModels(15, 60), true),
			saveOffered(t.Context(), c, "agy", sixty, true),
		)
	}))

	a := f.request(t, launch.HostID, host, msgwire.Request{Op: "models"})
	if !a.OK || len(a.Harnesses) != 3 {
		t.Fatalf("host models: %+v", a)
	}
	got := a.Harnesses[2]
	if got.Harness != "agy" || len(got.Models) != 60 {
		t.Fatalf("agy models: harness=%q len=%d, want 60", got.Harness, len(got.Models))
	}
	for i, m := range got.Models {
		if m.Value != sixty[i].Value || m.Name != sixty[i].Name || m.Description != sixty[i].Description ||
			len(m.Efforts) != 4 || m.DefaultEffort != "high" {
			t.Fatalf("model %d mismatch: %+v", i, m)
		}
	}
	wireBytes, err := marshalWire(a)
	check(t, err)
	if len(wireBytes) > msgwire.MaxAnswer {
		t.Fatalf("noclip-api models response is %d bytes, exceeds msgwire.MaxAnswer %d", len(wireBytes), msgwire.MaxAnswer)
	}

	// Exercise the real noclip-api models --json CLI binary end-to-end against the 60-model socket reply.
	code, cliOut, cliErr := f.command(t, host, "", "models", "--json")
	if code != 0 || cliErr != "" {
		t.Fatalf("noclip-api models --json exit %d stderr=%q", code, cliErr)
	}
	var cliGot struct {
		Harnesses []msgwire.Harness `json:"harnesses"`
	}
	check(t, json.Unmarshal([]byte(cliOut), &cliGot))
	if len(cliGot.Harnesses) != 3 || cliGot.Harnesses[2].Harness != "agy" || len(cliGot.Harnesses[2].Models) != 60 {
		t.Fatalf("CLI models --json: %d harnesses, agy len=%d", len(cliGot.Harnesses), len(cliGot.Harnesses[2].Models))
	}
	if m := cliGot.Harnesses[2].Models[59]; m.Value != sixty[59].Value || m.DefaultEffort != "high" || len(m.Efforts) != 4 {
		t.Fatalf("CLI model 59 mismatch: %+v", m)
	}

	// Worst-case 4 harnesses all filled to maxOffered (24 KiB each) in a single models reply.
	heavy := joined(syntheticModels(60, 256), nil)
	var wireModels []msgwire.Model
	for _, m := range heavy {
		wireModels = append(wireModels, msgwire.Model{
			Value: m.Value, Name: m.Name, Description: m.Description,
			Efforts: m.Efforts, DefaultEffort: m.Usual,
		})
	}
	worst := msgwire.Answer{
		OK: true,
		Harnesses: []msgwire.Harness{
			{Harness: "claude", Name: "Claude Code", Models: wireModels},
			{Harness: "codex", Name: "Codex", Models: wireModels},
			{Harness: "agy", Name: "Antigravity", Models: wireModels},
			{Harness: "extra", Name: "Extra", Models: wireModels},
		},
	}
	worstWire, err := marshalWire(worst)
	check(t, err)
	if len(worstWire) > msgwire.MaxAnswer {
		t.Fatalf("worst-case 4-harness models response is %d bytes, exceeds msgwire.MaxAnswer %d", len(worstWire), msgwire.MaxAnswer)
	}
	t.Logf("noclip-api models wire size: 3-harness(60 on agy)=%dB, worst-case 4x24KiB=%dB (limit=%dB)",
		len(wireBytes), len(worstWire), msgwire.MaxAnswer)
}
