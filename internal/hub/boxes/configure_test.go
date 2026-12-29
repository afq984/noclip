package boxes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// chooser is an agent on the host whose harness tells its models, for the app to
// choose from. Each of its runs adds its model and effort arguments to dir/args.
type chooser struct {
	*fleet
	dir, agent string
	keys       int
}

// newChooser starts one, with a first message if there is any, and returns once it
// uses what is wanted then.
func newChooser(t *testing.T, first, want string) *chooser {
	t.Helper()
	c := &chooser{fleet: hostFleet(t), dir: t.TempDir()}
	c.s.Host.RunKey = []byte("key")
	cli := path.Join(c.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(path.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\nargs=\nwhile [ $# -gt 0 ]; do\ncase $1 in --model|--effort) args=\"$args $1 $2\";; esac; shift\ndone\n"+
		"echo \"run$args\" >>"+c.dir+"/args\nset -- "+c.dir+"\n"+withModels), 0700))
	c.paired(t, "device")
	q := AgentStart{Device: "device", Key: "start", Box: launch.HostID, Harness: "claude"}
	if first != "" {
		q.Message = StartMessage{RID: randomRID(), Text: first}
	}
	made, err := c.m.StartAgent(t.Context(), c.s, q)
	check(t, err)
	c.agent = made.Agent
	c.uses(t, launch.HostID, c.agent, want)
	return c
}

// configure is what comes of a choice under a new key: what the agent uses then,
// or the error.
func (c *chooser) configure(t *testing.T, model, effort string) string {
	t.Helper()
	c.keys++
	return c.under(t, "k"+strconv.Itoa(c.keys), model, effort)
}

func (c *chooser) under(t *testing.T, key, model, effort string) string {
	t.Helper()
	got, err := c.m.ConfigureAgent(t.Context(), AgentChoice{Device: "device", Key: key, Box: launch.HostID, Agent: c.agent,
		Run: c.driverOf(t, launch.HostID, c.agent).Run, Model: model, Effort: effort})
	switch {
	case errors.Is(err, ErrNoModels):
		return "not offered"
	case err != nil:
		return err.Error()
	}
	return strings.TrimSpace(got.Value + " " + got.Effort)
}

// resume resumes the agent, which it stops first if it runs.
func (c *chooser) resume(t *testing.T) {
	t.Helper()
	c.keys++
	was := c.driverOf(t, launch.HostID, c.agent)
	run := was.Run
	if was.State == "live" {
		check(t, c.m.StopAgent(t.Context(), AgentStop{Device: "device", Key: strconv.Itoa(c.keys), Box: launch.HostID, Agent: c.agent, Run: run}))
		c.ended(t, launch.HostID, c.agent)
	}
	run, err := c.m.ResumeAgent(t.Context(), c.s, AgentResume{Device: "device", Key: strconv.Itoa(c.keys), Box: launch.HostID, Agent: c.agent, Run: run})
	check(t, err)
	until(t, "the next run", func() bool {
		d := c.driverOf(t, launch.HostID, c.agent)
		return d.Run == run && d.State == "live"
	})
}

// resumed resumes the agent, and returns the new run's arguments.
func (c *chooser) resumed(t *testing.T) string {
	t.Helper()
	c.resume(t)
	c.uses(t, launch.HostID, c.agent, "Big 1.0 low") // as the stand-in always begins
	return c.lastRun(t)
}

func (c *chooser) lastRun(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(c.dir + "/args")
	check(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return lines[len(lines)-1]
}

// The user's choice holds at once, and in the next runs. What the harness
// doesn't offer, or refuses, changes nothing.
func TestConfigureAgent(t *testing.T) {
	c := newChooser(t, "", "Big 1.0 low")
	if got := c.resumed(t); got != "run" {
		t.Errorf("nothing chosen: %q", got)
	}
	is := func(got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	is(c.configure(t, "big", ""), "big low") // which "default" stands for, too
	is(c.configure(t, "", "high"), "big high")
	c.uses(t, launch.HostID, c.agent, "Big 1.0 high")
	had := len(subtypes(t, c.dir))
	is(c.configure(t, "huge", ""), "not offered")
	is(c.configure(t, "", "highest"), "not offered")
	is(c.configure(t, "small", "low"), "not offered")
	if got := subtypes(t, c.dir); len(got) != had {
		t.Error("was asked", got[had:])
	}
	is(c.configure(t, "closed", ""), "the harness refused: Not for you.")
	is(c.resumed(t), "run --model big --effort high")
	is(c.configure(t, "small", ""), "small")
	is(c.configure(t, "default", "low"), "default low")
	is(c.resumed(t), "run --model default --effort low")

	// One key changes it once.
	is(c.under(t, "same", "big", "high"), "big high")
	had = len(subtypes(t, c.dir))
	is(c.under(t, "same", "big", "high"), "big high")
	for _, q := range subtypes(t, c.dir)[had:] {
		if q != "get_settings" { // the hub may still be asking after the first change
			t.Error("again, it was asked", q)
		}
	}
	is(c.under(t, "same", "small", ""), ErrKeyReused.Error())
	if _, err := c.m.ConfigureAgent(t.Context(), AgentChoice{Device: "device", Key: "old", Box: launch.HostID, Agent: c.agent,
		Run: "j-old", Model: "small"}); err != AgentState("run_changed") {
		t.Error("another run:", err)
	}
	// The record says what holds also if the app doesn't wait for the answer.
	r, k, _, err := c.m.asks(t.Context(), launch.HostID, c.agent)
	check(t, err)
	_, err = r.ask(k, request{Source: "device", Key: "configure/gone/effort", Kind: "effort"}, "low")
	check(t, err)
	c.uses(t, launch.HostID, c.agent, "Big 1.0 low")
}

// A new agent uses what the user chose of what the harness listed last, and so do
// its later runs. The app has that list with the box.
func TestStartChoices(t *testing.T) {
	c := newChooser(t, "", "Big 1.0 low")
	until(t, "the list", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.last[launch.HostID].ModelsOf["claude"]) == 4
	})
	c.mu.Lock() // whoever is told of the box is slow, and the agent answers all the same
	_, err := c.m.AgentModels(t.Context(), launch.HostID, c.agent)
	c.mu.Unlock()
	check(t, err)
	start := func(key, model, effort string) error {
		made, err := c.m.StartAgent(t.Context(), c.s, AgentStart{Device: "device", Key: key, Box: launch.HostID, Harness: "claude", Model: model, Effort: effort})
		if err == nil {
			c.agent = made.Agent
			c.uses(t, launch.HostID, c.agent, "Big 1.0 low") // as the stand-in always begins
		}
		return err
	}
	for _, x := range []struct{ model, effort, run string }{
		{"small", "", "run --model small"},
		{"", "high", "run --effort high"},
		{"default", "", "run --model default"}, // which the user's settings may not have
		{"big", "high", "run --model big --effort high"},
	} {
		if err := start(x.run, x.model, x.effort); err != nil {
			t.Fatal(x, err)
		}
		if got := c.lastRun(t); got != x.run {
			t.Errorf("began with %q, want %q", got, x.run)
		}
		if got := c.resumed(t); got != x.run {
			t.Errorf("resumed with %q, want %q", got, x.run)
		}
		run := c.driverOf(t, launch.HostID, c.agent).Run
		if s, err := scanStart(c.db.DB.QueryRow(selectStart+" WHERE job=?", run)); err != nil || s.Requested != (startChoices{}) {
			t.Error("a Resume asked for", s.Requested, err)
		}
	}
	agent := c.agent
	if err := start("run --model big --effort high", "big", "high"); err != nil || c.agent != agent {
		t.Error("the same start again:", err, c.agent, agent)
	}
	if err := start("run --model big --effort high", "big", "low"); err != ErrKeyReused {
		t.Error("another effort under its key:", err)
	}
	if got := c.configure(t, "small", ""); got != "small" {
		t.Fatal(got)
	}
	if got := c.resumed(t); got != "run --model small --effort high" {
		t.Errorf("after another choice: %q", got)
	}
	for _, x := range [][2]string{{"huge", ""}, {"", "highest"}, {"small", "low"}} {
		if err := start("not listed", x[0], x[1]); err != ErrNotOffered {
			t.Error(x, err)
		}
	}
	c.exec(t, "DELETE FROM agent_models")
	if err := start("no list", "big", ""); err != ErrNotOffered {
		t.Error("without a list:", err)
	}
}

// A box offers what its own latest agent was told, or else the latest of all.
func TestOffered(t *testing.T) {
	f := newFixture(t)
	is := func(box, want string) {
		t.Helper()
		list, err := records{f.db}.offered(t.Context(), box, "claude")
		check(t, err)
		if got := fmt.Sprint(Choices(list)); got != want {
			t.Errorf("%s offers %s, want %s", box, got, want)
		}
	}
	is("one", "[]")
	for i, x := range [][2]string{{"one", "new"}, {"one", "old"}, {"two", "newest"}, {"two", "undated"}} {
		f.exec(t, `INSERT INTO agent_models(box,agent,job,list,model,effort,since,due,message) VALUES(?1,?2,?2,json_array(json_object('value',?2,'name',?2)),'','',0,0,0)`, x[0], x[1])
		if x[1] != "undated" {
			f.exec(t, "INSERT INTO run_starts(box,job,at) VALUES(?,?,?)", x[0], x[1], []int{2, 1, 3}[i])
		}
	}
	is("one", "[{new new  [] }]")
	is("two", "[{newest newest  [] }]")
	is("three", "[{newest newest  [] }]")
	f.exec(t, "UPDATE agent_models SET list='[]' WHERE job IN ('new','newest')") // which offers nothing
	is("one", "[{old old  [] }]")
	is("two", "[{undated undated  [] }]")
	is("three", "[{old old  [] }]")
	f.exec(t, "UPDATE agent_models SET list='[{' WHERE job='old'")
	is("one", "[]")
	is("two", "[{undated undated  [] }]")
}

// What a command that the user sends changes is a choice like the app's, in the
// user's word for a model, if there is one. A command that changes nothing isn't.
func TestConfiguredByMessage(t *testing.T) {
	c := newChooser(t, "", "Big 1.0 low")
	is := func(want string) {
		t.Helper()
		if got := c.resumed(t); got != want {
			t.Errorf("resumed with %q, want %q", got, want)
		}
	}
	if got := c.configure(t, "big", "high"); got != "big high" {
		t.Fatal(got)
	}
	asked := func() (n int) { // how often the harness has said what it uses
		check(t, c.db.DB.QueryRow("SELECT count(*) FROM box_events e JOIN box_requests r ON r.box=e.box AND r.hub_id=e.matched_hub_id WHERE r.kind='settings'").Scan(&n))
		return n
	}
	n := asked()
	c.message(t, "device", launch.HostID, c.agent, "/model")
	until(t, "another look", func() bool { return asked() > n })
	is("run --model big --effort high")

	// Stopped before the harness has said what it uses.
	check(t, os.WriteFile(c.dir+"/mute", nil, 0600))
	c.message(t, "device", launch.HostID, c.agent, "/model")
	until(t, "the question", func() bool { _, err := os.Stat(c.dir + "/mute"); return err != nil })
	c.message(t, "device", launch.HostID, c.agent, "Nor does a message wait for that.")
	until(t, "the message", func() bool {
		data, err := os.ReadFile(c.dir + "/in")
		return err == nil && strings.Contains(string(data), "Nor does")
	})
	is("run --model big --effort high")

	c.message(t, "device", launch.HostID, c.agent, "/model small[1m]")
	c.uses(t, launch.HostID, c.agent, "Small")
	is("run --model small[1m] --effort high")
	c.message(t, "device", launch.HostID, c.agent, "/config model=small")
	c.uses(t, launch.HostID, c.agent, "Small")
	is("run --model small-1 --effort high")
	c.message(t, "device", launch.HostID, c.agent, "/effort max")
	c.uses(t, launch.HostID, c.agent, "Big 1.0 max")
	is("run --model small-1 --effort max")
}

// Such a command can also be a start's own message, or follow another at once.
func TestConfiguredByCommands(t *testing.T) {
	for _, x := range []struct{ first, uses, resumed string }{
		{"/model small", "Small", "run --model small"},
		{"/effort max", "Big 1.0 max", "run --effort max"},
		{"/model", "Big 1.0 low", "run"},
	} {
		if got := newChooser(t, x.first, x.uses).resumed(t); got != x.resumed {
			t.Errorf("%s: resumed with %q, want %q", x.first, got, x.resumed)
		}
	}
	// Two, one right after the other.
	c := newChooser(t, "", "Big 1.0 low")
	c.message(t, "device", launch.HostID, c.agent, "/effort max")
	c.message(t, "device", launch.HostID, c.agent, "/model small")
	c.uses(t, launch.HostID, c.agent, "Small")
	if got := c.resumed(t); got != "run --model small --effort max" {
		t.Errorf("two commands: resumed with %q", got)
	}
}

// The latest choice is the one that the harness took last, whenever it was asked
// for. It's no choice before the harness has said so.
func TestChosen(t *testing.T) {
	f := newFixture(t)
	b, k := f.claudeAgent(t)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	r, n := records{f.db}, 0
	do := func(change func(context.Context, *sql.Conn) error) {
		t.Helper()
		check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error { return change(t.Context(), c) }))
	}
	is := func(want string) {
		t.Helper()
		model, err := chosen(t.Context(), f.db.DB, k.Box, "one", "model")
		check(t, err)
		effort, err := chosen(t.Context(), f.db.DB, k.Box, "one", "effort")
		check(t, err)
		if got := fmt.Sprint(model, "/", effort); got != want {
			t.Errorf("chosen: %s, want %s", got, want)
		}
	}
	asks := func(kind, to string) int64 { // for a request of the app's or a question
		t.Helper()
		n++
		w := input{child: k, request: request{Source: "device", Key: fmt.Sprint("configure/", n), Kind: kind}}
		line, err := claudeLine(claude.ModelLine(claude.LineID(k.Box, w.Source, w.Key), kind, to))
		check(t, err)
		w.inputLine, w.LineBytes = line, len(line.Body)
		w, send, err := r.saveAsk(t.Context(), w, to)
		if check(t, err); !send {
			t.Fatal("not to be sent")
		}
		check(t, r.settleInput(t.Context(), w, client.Written))
		return int64(w.HubID)
	}
	answers := func(id int64, kind, payload string) {
		t.Helper()
		do(func(ctx context.Context, c *sql.Conn) error { return saveModels(ctx, c, k, kind, id, []byte(payload)) })
	}
	uses := func(id int64, model, effort string) {
		t.Helper()
		answers(id, "settings", fmt.Sprintf(`{"applied":{"model":%q,"effort":%q}}`, model, effort))
	}
	says := func(text string) (turn string) {
		t.Helper()
		n++
		s := prompt(b, k)
		s.RID, s.Text = fmt.Sprintf("b%064d", n), text
		line, err := s.lineFor("claude")
		check(t, err)
		do(func(ctx context.Context, c *sql.Conn) error { _, err := saveSend(ctx, c, s, k, "", line); return err })
		return line.LineID
	}
	done := func(turn string) { // a turn in which the harness did what a message said
		t.Helper()
		do(func(ctx context.Context, c *sql.Conn) error {
			return commandDone(ctx, c, k, event{Kind: "result", Turn: turn, Payload: []byte(`{"command":"any"}`)})
		})
	}

	answers(asks("models", ""), "models", `{"models":[{"value":"m"}]}`)
	uses(asks("settings", ""), "m", "low")
	is("/")
	big := asks("model", "big")
	is("/")
	answers(big, "model", `{"model":"big-1"}`)
	is("big/")
	uses(asks("settings", ""), "big-1", "high") // which follows from the model, and nobody chose
	is("big/")

	// A message that waited for the turn's end is later than what the app asked for
	// after it.
	queued := says("/model small ")
	answers(asks("model", "big"), "model", `{"model":"big-1"}`)
	early := asks("settings", "")
	done(queued)
	uses(early, "big-1", "high")
	is("big/")
	uses(asks("settings", ""), "small-1", "high")
	is("small/")

	// The app is later than the message, whose effect wasn't told yet.
	done(says("/model other"))
	answers(asks("model", "big"), "model", `{"model":"big-1"}`)
	uses(asks("settings", ""), "big-1", "high")
	is("big/")

	done(says("/effort max"))
	uses(asks("settings", ""), "big-1", "max")
	is("big/max")
	done(says("/model")) // which only says it
	uses(asks("settings", ""), "big-1", "max")
	done(says("/model no-such-model"))
	uses(asks("settings", ""), "big-1", "max")
	is("big/max")
	done("not a message of the user's")
	uses(asks("settings", ""), "small-1", "low")
	is("big/max")
	done(says("/config model=big"))
	uses(asks("settings", ""), "big-1", "")
	is("big-1/max")
}
