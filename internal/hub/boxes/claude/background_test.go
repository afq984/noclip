package claude

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// feedBackground decodes frames after c, and gives what the state then says of the work in
// the background: the counts, each listed task, and whether one had no room.
func feedBackground(t *testing.T, c *Checkpoint, lines ...string) (got string, recounted bool) {
	t.Helper()
	o, err := Decode(Input{Checkpoint: *c, Session: session, Stdout: frames(lines...)})
	if err != nil || len(o.Faults) > 0 {
		t.Fatal(err, o.Faults)
	}
	*c = Checkpoint{Stdout: c.Stdout + o.Stdout, Version: o.Version, State: o.State}
	var saved state
	if err := json.Unmarshal(o.State, &saved); err != nil {
		t.Fatal(err)
	}
	b := saved.Background
	if b == nil {
		return "", o.Recounted
	}
	got = fmt.Sprintf("%d+%d", b.Agents, b.Commands)
	for _, x := range b.Tasks {
		got += fmt.Sprintf(" %s:%s:%s:%s:%d", x.ID, x.Kind, x.Type, x.Description, x.StartedAt)
		if x.Call != "" {
			got += ":" + x.Call
		}
	}
	if b.Unlisted {
		got += " unlisted"
	}
	return got, o.Recounted
}

func listFrame(tasks ...string) string {
	return `{"type":"system","subtype":"background_tasks_changed","tasks":[` + strings.Join(tasks, ",") + `]}`
}

// Each list replaces the one before, and the decoder says when the work differs.
func TestBackground(t *testing.T) {
	task := func(kind string) string { return `{"task_id":"` + kind + `","task_type":"` + kind + `"}` }
	var c Checkpoint
	for _, step := range []struct {
		frame, want string
		recounted   bool
	}{
		{listFrame(), "", false},
		{listFrame(task("local_bash"), task("monitor_ws"), task("monitor_mcp"), task("mcp_task")),
			"0+4 local_bash:command:::0 monitor_ws:command:::0 monitor_mcp:command:::0 mcp_task:command:::0", true},
		{listFrame(task("local_agent"), task("local_workflow"), task("remote_agent"), task("something_new")),
			"4+0 local_agent:agent:::0 local_workflow:agent:::0 remote_agent:agent:::0 something_new:agent:::0", true},
		{listFrame(task("local_agent"), task("local_bash"), `{"task_id":"a","task_type":"monitor_ws","ambient":true}`),
			"1+1 local_agent:agent:::0 local_bash:command:::0", true},
		// What was there keeps its place.
		{listFrame(task("local_bash"), task("in_process_teammate"), task("local_agent")),
			"2+1 local_agent:agent:::0 local_bash:command:::0 in_process_teammate:agent:::0", true},
		{listFrame(task("local_agent"), task("local_bash"), task("in_process_teammate")),
			"2+1 local_agent:agent:::0 local_bash:command:::0 in_process_teammate:agent:::0", false},
		{`{"type":"system","subtype":"background_tasks_changed","tasks":7}`, // damaged: nothing is known to differ
			"2+1 local_agent:agent:::0 local_bash:command:::0 in_process_teammate:agent:::0", false},
		{listFrame(`{"task_id":"b","task_type":"local_agent","subagent_type":"Explore","description":"Look","start_time":1798158065963}`),
			"1+0 b:agent:Explore:Look:1798158065963", true},
		{listFrame(`{"task_id":"b","task_type":"local_agent","subagent_type":7,"description":[],"start_time":"soon"}`, `{"task_type":"local_agent"}`),
			"2+0 b:agent:::0", true}, // without an ID it's only counted
		{listFrame(), "", true},
	} {
		if got, recounted := feedBackground(t, &c, step.frame); got != step.want || recounted != step.recounted {
			t.Errorf("after %s: %q %v, want %q %v", step.frame, got, recounted, step.want, step.recounted)
		}
	}
}

// A subagent that the turn waits for is in no list. It counts from its start to
// its end, or to the turn's.
func TestBackgroundWaited(t *testing.T) {
	const opens = `{"type":"system","subtype":"init","session_id":"` + session + `"}`
	const result = `{"type":"result","subtype":"success","is_error":false}`
	started := func(id, more string) string {
		return `{"type":"system","subtype":"task_started","task_id":"` + id + `","description":"work ` + id + `","subagent_type":"Explore",` +
			`"written_at":"2026-12-25T00:21:05.955Z",` + more + `}`
	}
	ended := func(id string) string {
		return `{"type":"system","subtype":"task_notification","task_id":"` + id + `","status":"completed"}`
	}
	const waited = `"task_type":"local_agent","is_backgrounded":false`
	const inBack = `{"task_id":"back","task_type":"local_agent"}`
	const one, two, back = " one:agent:Explore:work one:1798158065955:toolu_1", " two:agent:Explore:work two:1798158065955", " back:agent:::0"
	var c Checkpoint
	for _, step := range []struct {
		frame, want string
		recounted   bool
	}{
		{started("early", waited), "", false}, // no turn waits for it, and none would end it
		{opens, "", false},
		{started("one", waited+`,"tool_use_id":"toolu_1"`), "1+0" + one, true},
		{started("one", waited), "1+0" + one, false},
		{started("listed", `"task_type":"local_agent","is_backgrounded":true`), "1+0" + one, false},
		{started("old", `"task_type":"local_agent"`), "1+0" + one, false},
		{started("shell", `"task_type":"local_bash","is_backgrounded":false`), "1+0" + one, false},
		{started("inner", waited+`,"parent_task_id":"one"`), "1+0" + one, false},
		{listFrame(inBack), "2+0" + one + back, true},
		{started("two", waited), "3+0" + one + back + two, true},
		{ended("back"), "3+0" + one + back + two, false}, // the list says so
		{ended("one"), "2+0" + back + two, true},
		{listFrame(inBack, `{"task_id":"two","task_type":"local_agent"}`), "2+0" + back + " two:agent:::0", true}, // sent to the back
		{ended("two"), "2+0" + back + " two:agent:::0", false},
		{listFrame(inBack), "1+0" + back, true},
		{started("lost", waited), "2+0" + back + " lost:agent:Explore:work lost:1798158065955", true},
		{result, "1+0" + back, false}, // the result is news by itself
	} {
		if got, recounted := feedBackground(t, &c, step.frame); got != step.want || recounted != step.recounted {
			t.Errorf("after %s: %q %v, want %q %v", step.frame, got, recounted, step.want, step.recounted)
		}
	}
}

// However many there are and whatever they are called, all are counted, the list
// is short, and the state can be saved.
func TestBackgroundBounds(t *testing.T) {
	var c Checkpoint
	many := []string{`{"task_type":"local_agent"}`} // without an ID it takes no room
	for i := range 498 {
		many = append(many, fmt.Sprintf(`{"task_id":"t%d","task_type":"local_agent","description":"%s"}`, i, strings.Repeat("é", 2500)))
	}
	// The list ends with the first that doesn't fit: trying each of very many is slow.
	many = append(many, `{"task_id":"small","task_type":"local_agent"}`)
	feedBackground(t, &c, listFrame(many...))
	var saved state
	if err := json.Unmarshal(c.State, &saved); err != nil {
		t.Fatal(err)
	}
	b := *saved.Background
	list, _ := json.Marshal(b.Tasks)
	// One that the turn waits for has no room, so nothing would tell of its end.
	full, _ := feedBackground(t, &c, `{"type":"system","subtype":"init","session_id":"`+session+`"}`,
		`{"type":"system","subtype":"task_started","task_id":"w","description":"`+strings.Repeat("w", 200)+`","task_type":"local_agent","is_backgrounded":false}`)
	if !strings.HasPrefix(full, "500+0 ") || strings.Contains(full, " w:") || !strings.HasSuffix(full, " unlisted") {
		t.Errorf("with one more that is waited for: %.40s", full)
	}
	// It may be all that runs, until the turn ends.
	if got, _ := feedBackground(t, &c, listFrame()); got != "0+0 unlisted" {
		t.Errorf("alone: %q", got)
	}
	if got, _ := feedBackground(t, &c, `{"type":"result","subtype":"success","is_error":false}`); got != "" {
		t.Errorf("after the turn: %q", got)
	}
	if b.Agents != 500 || len(b.Tasks) < 8 || len(list) > maxTasks || b.Tasks[len(b.Tasks)-1].ID == "small" || b.Tasks[0].Description != strings.Repeat("é", 100) {
		t.Errorf("%d agents, %d listed in %d bytes: %.300s", b.Agents, len(b.Tasks), len(list), list)
	}
	long := strings.Repeat(`\u0001`, 5000)
	got, _ := feedBackground(t, &c, listFrame(`{"task_id":"`+long+`","task_type":"local_agent"}`,
		`{"task_id":"a","task_type":"local_agent","subagent_type":"`+long+`","description":"`+long+`"}`))
	if want := "2+0 a:agent:" + strings.Repeat("\x01", 80) + ":" + strings.Repeat("\x01", 200) + ":0"; got != want {
		t.Errorf("%q", got)
	}
}
