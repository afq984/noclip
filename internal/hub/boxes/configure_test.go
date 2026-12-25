package boxes

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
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

func newChooser(t *testing.T) *chooser {
	t.Helper()
	c := &chooser{fleet: hostFleet(t), dir: t.TempDir()}
	c.s.Host.RunKey = []byte("key")
	cli := path.Join(c.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(path.Dir(cli), 0700))
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\nargs=\nwhile [ $# -gt 0 ]; do\ncase $1 in --model|--effort) args=\"$args $1 $2\";; esac; shift\ndone\n"+
		"echo \"run$args\" >>"+c.dir+"/args\nset -- "+c.dir+"\n"+withModels), 0700))
	made, err := c.m.StartAgent(t.Context(), c.s, AgentStart{Device: "device", Key: "start", Box: launch.HostID, Harness: "claude"})
	check(t, err)
	c.agent = made.Agent
	c.uses(t, launch.HostID, c.agent, "Big 1.0 low")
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

// resumed stops the agent and resumes it, and returns the new run's arguments.
func (c *chooser) resumed(t *testing.T) string {
	t.Helper()
	c.keys++
	run := c.driverOf(t, launch.HostID, c.agent).Run
	check(t, c.m.StopAgent(t.Context(), AgentStop{Device: "device", Key: strconv.Itoa(c.keys), Box: launch.HostID, Agent: c.agent, Run: run}))
	c.ended(t, launch.HostID, c.agent)
	run, err := c.m.ResumeAgent(t.Context(), c.s, AgentResume{Device: "device", Key: strconv.Itoa(c.keys), Box: launch.HostID, Agent: c.agent, Run: run})
	check(t, err)
	until(t, "the next run", func() bool {
		d := c.driverOf(t, launch.HostID, c.agent)
		return d.Run == run && d.State == "live"
	})
	c.uses(t, launch.HostID, c.agent, "Big 1.0 low") // as the stand-in always begins
	data, err := os.ReadFile(c.dir + "/args")
	check(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return lines[len(lines)-1]
}

// The user's choice holds at once, and in the next runs. What the harness
// doesn't offer, or refuses, changes nothing.
func TestConfigureAgent(t *testing.T) {
	c := newChooser(t)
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
	if got := subtypes(t, c.dir)[had:]; !slices.Equal(got, []string{"get_settings"}) {
		t.Error("again, it was asked", got)
	}
	is(c.under(t, "same", "small", ""), ErrKeyReused.Error())
	if _, err := c.m.ConfigureAgent(t.Context(), AgentChoice{Device: "device", Key: "old", Box: launch.HostID, Agent: c.agent,
		Run: "j-old", Model: "small"}); err != AgentState("run_changed") {
		t.Error("another run:", err)
	}
	// The record says what holds also if the app doesn't wait for the answer.
	r, k, err := c.m.asks(t.Context(), launch.HostID, c.agent)
	check(t, err)
	_, err = r.ask(k, request{Source: "device", Key: "configure/gone/effort", Kind: "effort"}, "low")
	check(t, err)
	c.uses(t, launch.HostID, c.agent, "Big 1.0 low")
}

// A /model that the user sends is a choice like the app's. One that changes
// nothing isn't.
func TestConfiguredByMessage(t *testing.T) {
	c := newChooser(t)
	c.paired(t, "device")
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
	if got := c.resumed(t); got != "run --model big --effort high" {
		t.Errorf("after /model alone: %q", got)
	}
	c.message(t, "device", launch.HostID, c.agent, "/model small")
	c.uses(t, launch.HostID, c.agent, "Small")
	if got := c.resumed(t); got != "run --model small-1 --effort high" {
		t.Errorf("after /model small: %q", got)
	}
}

// A choice whose answer the app didn't get counts, unless it never arrived. What
// a message changed counts once the harness has said it.
func TestChosen(t *testing.T) {
	f := newFixture(t)
	_, k := f.claudeAgent(t)
	var agent string
	check(t, f.db.DB.QueryRow("SELECT agent FROM box_starts WHERE job=?", k.Job).Scan(&agent))
	do := func(change func(*sql.Conn) error) { t.Helper(); check(t, f.db.Tx(t.Context(), change)) }
	is := func(want string) {
		t.Helper()
		model, err := chosen(t.Context(), f.db, k.Box, agent, "model")
		check(t, err)
		effort, err := chosen(t.Context(), f.db, k.Box, agent, "effort")
		check(t, err)
		if got := fmt.Sprint(model, "/", effort); got != want {
			t.Errorf("chosen: %s, want %s", got, want)
		}
	}
	says := func(id int64, model, effort string) {
		t.Helper()
		do(func(c *sql.Conn) error {
			return saveModels(t.Context(), c, k, "settings", id, asJSON(map[string]any{"applied": map[string]string{"model": model, "effort": effort}}))
		})
	}
	do(func(c *sql.Conn) error {
		return saveModels(t.Context(), c, k, "initialize", 1, []byte(`{"models":[{"value":"m"}]}`))
	})
	says(2, "m", "low")
	is("/")
	do(func(c *sql.Conn) error {
		return choose(t.Context(), c, input{child: k, request: request{Kind: "model"}, HubID: 3}, "m")
	})
	is("m/")
	says(4, "n", "high") // which follows from the model, and nobody chose
	is("m/")
	do(func(c *sql.Conn) error { return changedBy(t.Context(), c, k, "effort") })
	is("m/")
	says(5, "n", "high")
	is("m/")
	do(func(c *sql.Conn) error { return changedBy(t.Context(), c, k, "effort") })
	says(6, "n", "max")
	is("m/max")

	f.exec(t, "UPDATE box_processes SET startup='ready'")
	w := input{child: k, request: request{Source: "device", Key: "configure/1/effort", Kind: "effort"}}
	line, err := claudeLine(claude.ModelLine(claude.LineID(k.Box, w.Source, w.Key), "effort", "high"))
	check(t, err)
	w.inputLine, w.LineBytes = line, len(line.Body)
	w, send, err := records{f.db}.saveAsk(t.Context(), w, "high")
	if check(t, err); !send {
		t.Fatal("not to be sent")
	}
	is("m/high")
	check(t, records{f.db}.settleInput(t.Context(), w, client.NotWritten))
	is("m/max")
}
