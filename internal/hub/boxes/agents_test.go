package boxes

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
)

// What the records hold of one attempt, and what the app is told of it.
func TestAgents(t *testing.T) {
	process := func(set string) string { return "UPDATE box_processes SET " + set }
	ready := process("startup='ready'")
	ended := "UPDATE box_drivers SET disposition='ended'"
	target := "UPDATE box_drivers SET resume_job=job"
	fault := func(code string) string {
		return `INSERT INTO box_stream_ranges SELECT box,instance,process,'stdout','fault',0,NULL,'` + code + `','text from the box' FROM box_processes`
	}
	for _, c := range []struct {
		name          string
		queries       []string
		state, reason string
		resume        bool
		outcome       string
	}{
		{name: "not ready yet", queries: []string{process("startup='waiting'")}, state: "initializing"},
		{name: "ready", queries: []string{ready}, state: "live"},
		{name: "no answer yet", queries: []string{"UPDATE box_drivers SET disposition='starting'"}, state: "starting"},
		{name: "the box can't tell", queries: []string{"UPDATE box_drivers SET disposition='unknown'"}, state: "unconfirmed", reason: "start_unconfirmed"},
		{name: "exit unknown", queries: []string{ready, process("exit_unknown=1")}, state: "unconfirmed", reason: "exit_unknown"},
		{name: "input closing", queries: []string{ready, process("input_state='closing'")}, state: "stopping"},
		{name: "input closed", queries: []string{ready, process("input_state='closed'")}, state: "stopping"},
		{name: "exited, not cleaned up", queries: []string{ready, process("exit_code=0")}, state: "stopping"},
		{name: "a fault", queries: []string{ready, fault("oversized")}, state: "live", reason: "output_unusable"},
		{name: "a gap", queries: []string{ready, fault("gap")}, state: "live", reason: "stalled"},
		{name: "a reset", queries: []string{ready, fault("reset")}, state: "live", reason: "session_moved"},
		{name: "another session", queries: []string{ready, fault("session_change")}, state: "live", reason: "session_moved"},
		{name: "a move after another fault", queries: []string{ready, process("bad_move=1"), fault("gap")}, state: "live", reason: "session_moved"},
		{name: "stopped", queries: []string{ready, ended, target}, state: "stopped", resume: true},
		{name: "stopped in a turn", queries: []string{ready, ended, target, "UPDATE box_drivers SET resume_turn='t'"}, state: "stopped", resume: true, outcome: "unknown"},
		{name: "resume under way", queries: []string{target, "UPDATE box_drivers SET resume_turn='t', disposition='starting'"}, state: "starting", outcome: "unknown"},
		{name: "never started", queries: []string{"DELETE FROM box_processes", ended, "UPDATE box_starts SET outcome='notStarted',process=NULL"}, state: "failed", reason: "start_failed"},
		{name: "never ready", queries: []string{process("startup='failed'"), ended}, state: "failed", reason: "init_failed"},
		{name: "ended while getting ready", queries: []string{process("startup='waiting'"), ended}, state: "failed", reason: "init_failed"},
		{name: "ended with the start unanswered", queries: []string{"DELETE FROM box_processes", ended, "UPDATE box_starts SET outcome='unknown',process=NULL"}, state: "failed", reason: "start_failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			b := f.live(t, "i")
			start := f.original(t, b, "a", "create", 1, 7)
			f.exec(t, "UPDATE box_starts SET folder='/work'")
			for _, q := range c.queries {
				f.exec(t, q)
			}
			got, err := Agents(t.Context(), f.db, b.ID)
			check(t, err)
			want := hub.Agent{M: "box:" + b.ID, Term: "a", Name: "a", Box: &hub.BoxRef{Box: b.ID, Agent: "a"},
				Kind: "claude", HarnessName: "Claude Code", Status: "unknown", Cwd: "/work", Outcome: c.outcome,
				Conv:   &hub.Conv{Key: "claude/" + start.Session},
				Driver: &hub.Driver{State: c.state, Reason: c.reason, Run: start.Job, Resume: c.resume}}
			if !reflect.DeepEqual(got, []hub.Agent{want}) {
				t.Fatalf("got %s, want %s", asJSON(got), asJSON(want))
			}
		})
	}
}

// A hub that never used boxes has no tables to read.
func TestAgentsWithoutBoxes(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	check(t, err)
	defer db.Close()
	if got, err := Agents(t.Context(), db, "b-1"); err != nil || got != nil {
		t.Fatal(got, err)
	}
}

func asJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
