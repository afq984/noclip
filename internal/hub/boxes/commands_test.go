package boxes

import (
	"os"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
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
