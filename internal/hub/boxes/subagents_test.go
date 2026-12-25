package boxes

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
)

// The step of a subagent that was interrupted tells which one it was, though its
// result doesn't.
func TestInterruptedSubagentNamed(t *testing.T) {
	f := newPlayers(t)
	session := f.session(t, f.boss.Agent)
	projects := filepath.Join(f.s.Home, ".claude/projects/-tmp")
	check(t, os.MkdirAll(filepath.Join(projects, session, "subagents"), 0700))
	check(t, os.WriteFile(filepath.Join(projects, session, "subagents/agent-a1b2c3d4.meta.json"),
		[]byte(`{"agentType":"general-purpose","description":"Count","toolUseId":"toolu_1"}`), 0600))
	row := func(id, parent, typ, content string) string {
		return fmt.Sprintf(`{"type":%q,"uuid":%q,"parentUuid":%q,"timestamp":"2026-12-25T10:00:00Z","message":{"role":%[1]q,"content":[%[4]s]}}`+"\n", typ, id, parent, content)
	}
	stopped := func(call string) string {
		return `{"type":"tool_result","tool_use_id":"` + call + `","is_error":true,"content":"[Request interrupted by user for tool use]"}`
	}
	check(t, os.WriteFile(filepath.Join(projects, session+".jsonl"), []byte(
		row("r1", "", "user", `{"type":"text","text":"Count them"}`)+
			row("r2", "r1", "assistant", `{"type":"tool_use","id":"toolu_1","name":"Agent","input":{"description":"Count","prompt":"Count"}}`)+
			row("r3", "r2", "user", stopped("toolu_1"))+
			row("r4", "r3", "assistant", `{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"command":"sleep 9"}}`)+
			row("r5", "r4", "user", stopped("toolu_2"))), 0600))
	r, err := f.m.Converse(launch.HostID, f.boss.Agent)
	check(t, err)
	defer r.Close()
	named := map[string]string{}
	until(t, "both steps", func() bool {
		for _, e := range r.Next().Entries {
			for _, event := range e.Events {
				if event.Result != nil {
					named[event.Result.CallID] = event.Result.AgentID
				}
			}
		}
		return len(named) == 2
	})
	if want := map[string]string{"toolu_1": "a1b2c3d4", "toolu_2": ""}; !maps.Equal(named, want) {
		got, _ := json.Marshal(named)
		t.Errorf("the steps name %s", got)
	}
}
