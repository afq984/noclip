package claude

import (
	"encoding/json"
	"testing"
)

// Each list replaces the one before, and the decoder says when the counts
// differ.
func TestBackground(t *testing.T) {
	task := func(kind string) string { return `{"task_id":"` + kind + `","task_type":"` + kind + `"}` }
	list := func(tasks string) string {
		return `{"type":"system","subtype":"background_tasks_changed","tasks":` + tasks + `}`
	}
	var c Checkpoint
	for _, step := range []struct {
		tasks     string
		want      Background
		recounted bool
	}{
		{`[]`, Background{}, false},
		{"[" + task("local_bash") + "," + task("monitor_ws") + "," + task("monitor_mcp") + "," + task("mcp_task") + "]", Background{Commands: 4}, true},
		{"[" + task("local_agent") + "," + task("local_workflow") + "," + task("remote_agent") + "," + task("something_new") + "]", Background{Agents: 4}, true},
		{"[" + task("local_agent") + "," + task("local_bash") + `,{"task_id":"a","task_type":"monitor_ws","ambient":true}]`, Background{Agents: 1, Commands: 1}, true},
		{"[" + task("local_bash") + "," + task("in_process_teammate") + "]", Background{Agents: 1, Commands: 1}, false},
		{`7`, Background{Agents: 1, Commands: 1}, false}, // damaged: nothing is known to differ
		{`[]`, Background{}, true},
	} {
		o, err := Decode(Input{Checkpoint: c, Session: session, Stdout: frames(list(step.tasks))})
		if err != nil {
			t.Fatal(err)
		}
		c = Checkpoint{Stdout: o.Stdout, Stderr: o.Stderr, Version: o.Version, State: o.State}
		var saved state
		if err := json.Unmarshal(o.State, &saved); err != nil {
			t.Fatal(err)
		}
		got := Background{}
		if saved.Background != nil {
			got = *saved.Background
		}
		if got != step.want || o.Recounted != step.recounted || (saved.Background == nil) != (step.want == Background{}) {
			t.Errorf("after %s: %+v recounted %v, want %+v %v", step.tasks, got, o.Recounted, step.want, step.recounted)
		}
		if len(o.Live) != 1 {
			t.Errorf("after %s: %d frames passed on", step.tasks, len(o.Live))
		}
	}
}
