package boxes

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/store"
)

// withCommands is a harness that lists its commands as it starts, and a new list at
// each message.
const withCommands = `#!/bin/sh
while read -r line; do
	case $line in
	*'"initialize"'*) id=${line#*\"request_id\":\"}; id=${id%%\"*}
		printf '{"type":"control_response","response":{"request_id":"%s","subtype":"success","response":{"commands":[%s,%s]}}}\n' \
			"$id" '{"name":"ship","description":"Ship it"}' '{"name":"clear","builtin":true}';;
	*'"text":"'*) echo '{"type":"system","subtype":"commands_changed","commands":[{"name":"tidy"},{"name":"clear","builtin":true}]}';;
	esac
done`

// The app gets the commands that the harness told last, also of an agent that has ended.
func TestAgentCommands(t *testing.T) {
	c := newChooser(t, "", "Big 1.0 low")
	is := func(want string) {
		t.Helper()
		until(t, want, func() bool {
			list, err := c.m.AgentCommands(t.Context(), launch.HostID, c.agent)
			check(t, err)
			return string(asJSON(list)) == want
		})
	}
	if _, err := c.m.AgentCommands(t.Context(), launch.HostID, "none"); err != ErrNoAgent {
		t.Fatal("no such agent:", err)
	}
	is("[]") // this harness tells none

	cli := c.s.Home + "/.local/bin/claude"
	other, err := os.ReadFile(cli)
	check(t, err)
	check(t, os.WriteFile(cli, []byte(withCommands), 0o700))
	c.resume(t)
	const first = `[{"name":"ship","description":"Ship it","own":true},{"name":"clear"}]`
	is(first)

	// Without a row, as after an update, there are the names of the answer to Initialize.
	c.exec(t, "DELETE FROM agent_commands")
	is(first)
	c.exec(t, `UPDATE box_events SET payload=CAST(json_set(CAST(payload AS TEXT),'$.commands',json('["ship","clear"]')) AS BLOB)
		WHERE json_type(CAST(payload AS TEXT),'$.commands')='array'`)
	is(`[{"name":"ship"},{"name":"clear"}]`)

	c.message(t, "device", launch.HostID, c.agent, "Hello")
	const second = `[{"name":"tidy","own":true},{"name":"clear"}]`
	is(second)
	c.stopAgent(t, launch.HostID, c.agent)
	c.ended(t, launch.HostID, c.agent)
	is(second)

	check(t, os.WriteFile(cli, other, 0o700))
	c.resume(t)
	is("[]")
}

// Verify buildAgentCommandsSQL scopes each custom commandsTable to its owning harness
// via CASE d.harness and quotes identifiers so SQL reserved keywords execute safely.
func TestBuildAgentCommandsSQLIsolationAndQuoting(t *testing.T) {
	db, err := store.OpenWithBoxes(filepath.Join(t.TempDir(), "state"))
	check(t, err)
	defer db.Close()
	_, err = db.DB.Exec(`
		CREATE TABLE "order" (box TEXT NOT NULL, agent TEXT NOT NULL, list TEXT NOT NULL, PRIMARY KEY(box, agent));
		INSERT INTO boxes(id,label,created_at,home,config_home,data_home,runtime_dir,state_dir,phase,create_device,create_key,create_label,create_harnesses)
			VALUES('b-1','B',1,'/h','/c','/d','/r','/s','creating','dev','k','B','["claude","codex","alpha"]');
		INSERT INTO box_settings(box,revision,program,harnesses,picks,state_dir,protect) VALUES('b-1',1,'p','["claude","codex","alpha"]','[]','/s','[]');
		UPDATE boxes SET phase='running',desired_revision=1,launch_revision=1 WHERE id='b-1';
		INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at) VALUES('b-1','i-1',1,1,1);
		INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,outcome,process)
			VALUES('b-1','i-1',1,'j-1','agent','dev','k1','a-1','codex',1,'started',1),
			      ('b-1','i-1',2,'j-2','agent','dev','k2','a-2','alpha',1,'started',2),
			      ('b-1','i-1',3,'j-3','agent','dev','k3','a-3','beta',1,'started',3);
		INSERT INTO box_drivers(box,agent,job,harness,name,disposition)
			VALUES('b-1','a-1','j-1','codex','c','live'),
			      ('b-1','a-2','j-2','alpha','a','live'),
			      ('b-1','a-3','j-3','beta','b','live');
		INSERT INTO codex_lists(box,agent,list) VALUES('b-1','a-1','[{"name":"from-codex"}]'),('b-1','a-2','[{"name":"wrong-codex"}]'),('b-1','a-3','[{"name":"wrong-codex"}]');
		INSERT INTO "order"(box,agent,list) VALUES('b-1','a-1','[{"name":"wrong-order"}]'),('b-1','a-2','[{"name":"from-order"}]'),('b-1','a-3','[{"name":"wrong-order"}]');
		INSERT INTO agent_commands(box,agent,list) VALUES('b-1','a-3','[{"name":"from-common"}]');
	`)
	check(t, err)

	if !validSQLTable("order") {
		t.Fatal(`validSQLTable("order") = false, want true`)
	}
	list := []Harness{{Kind: "codex"}, {Kind: "alpha"}, {Kind: "beta"}}
	reg := map[string]codec{
		"codex": {commandsTable: "codex_lists"},
		"alpha": {commandsTable: "order"},
		"beta":  {},
	}
	query := buildAgentCommandsSQL(list, reg)
	for agent, want := range map[string]string{
		"a-1": `[{"name":"from-codex"}]`,
		"a-2": `[{"name":"from-order"}]`,
		"a-3": `[{"name":"from-common"}]`,
	} {
		var harness, got string
		check(t, db.DB.QueryRow(query, "b-1", agent).Scan(&harness, &got))
		if got != want {
			t.Errorf("agent %s (%s): got %s, want %s", agent, harness, got, want)
		}
	}
}
