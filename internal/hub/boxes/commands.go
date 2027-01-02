package boxes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

var agentCommandsQuery string

func agentCommandsSQL() string {
	return buildAgentCommandsSQL(harnesses, codecs)
}

func buildAgentCommandsSQL(list []Harness, reg map[string]codec) string {
	var when, joins strings.Builder
	aliasByTable := map[string]string{}
	n := 0
	for _, h := range list {
		table := reg[h.Kind].commandsTable
		if table == "" {
			continue
		}
		alias, ok := aliasByTable[table]
		if !ok {
			alias = fmt.Sprintf("x%d", n)
			aliasByTable[table] = alias
			joins.WriteString(` LEFT JOIN "` + table + `" ` + alias + ` USING(box,agent)`)
			n++
		}
		when.WriteString(" WHEN '" + strings.ReplaceAll(h.Kind, "'", "''") + "' THEN " + alias + ".list")
	}
	custom := ""
	if when.Len() > 0 {
		custom = "CASE d.harness" + when.String() + " END,"
	}
	return `SELECT d.harness,coalesce(` + custom + `c.list,
		(SELECT CAST(e.payload AS TEXT)->'commands' FROM box_requests r
			JOIN box_events e INDEXED BY box_event_match ON e.box=r.box AND e.matched_hub_id=r.hub_id
			WHERE r.box=d.box AND r.source='hub' AND r.request_key='init:'||d.job AND e.kind='control_ok'), '[]')
		FROM box_drivers d LEFT JOIN agent_commands c USING(box,agent)` + joins.String() + `
		WHERE d.box=? AND d.agent=?`
}

// saveCommands saves which commands an agent's harness takes, as payload says.
func saveCommands(ctx context.Context, c *sql.Conn, k child, payload []byte) error {
	var harness string
	if err := c.QueryRowContext(ctx, `SELECT harness FROM box_starts WHERE box=? AND job=?`, k.Box, k.Job).Scan(&harness); err != nil {
		return err
	}
	if save := codecs[harness].saveCommands; save != nil {
		return save(ctx, c, k, payload)
	}
	return changeOne(ctx, c, `INSERT OR REPLACE INTO agent_commands(box,agent,list)
		SELECT box,agent,coalesce(CAST(?3 AS TEXT)->'commands','[]') FROM box_starts WHERE box=?1 AND job=?2`, k.Box, k.Job, payload)
}

// AgentCommands is what an agent's harness said last that it takes as commands, in
// its order. It is empty if the harness has said none.
//
// An agent that began under a hub from before agent_commands has no row until its
// list changes. Its answer to Initialize was saved with the names alone. Once no
// such agent runs any more, this can go, with SlashCommand's UnmarshalJSON.
func (m *Manager) AgentCommands(ctx context.Context, box, agent string) (list []adapter.SlashCommand, err error) {
	var harness, said string
	err = m.store.DB.QueryRowContext(ctx, agentCommandsQuery, box, agent).Scan(&harness, &said)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoAgent
	}
	if err == nil {
		err = json.Unmarshal([]byte(said), &list)
	}
	if usual := codecs[harness].commands; err == nil && len(list) == 0 && usual != nil {
		list = usual()
	}
	return cutList(list), err
}

// maxList is the most that the app gets of an agent's commands, as JSON.
const maxList = 64 << 10

// cutList cuts a list to maxList. Of the skills that have gone the last to go stay: the app can say
// so while the user types, and the hub refuses the others when they come. Should what the agent has
// now be too much by itself, none of those stay, and skills lose their descriptions, and then go, each
// from the end.
func cutList(list []adapter.SlashCommand) []adapter.SlashCommand {
	size := func(c adapter.SlashCommand) int {
		b, _ := json.Marshal(c)
		return len(b) + len(",")
	}
	skill := func(c adapter.SlashCommand) bool { return !c.Gone && (c.Own || c.Files) }
	room := maxList - len("[")
	for _, c := range list {
		if !c.Gone {
			room -= size(c)
		}
	}
	full := room < 0
	for i := len(list) - 1; i >= 0 && room < 0; i-- {
		if c := &list[i]; skill(*c) {
			room += size(*c)
			c.Description = ""
			room -= size(*c)
		}
	}
	for i := len(list) - 1; i >= 0 && room < 0; i-- {
		if skill(list[i]) {
			room += size(list[i])
			list = slices.Delete(list, i, i+1)
		}
	}
	return slices.DeleteFunc(list, func(c adapter.SlashCommand) bool {
		if !c.Gone {
			return false
		}
		room -= size(c)
		return full || room < 0
	})
}
