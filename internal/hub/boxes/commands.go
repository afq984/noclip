package boxes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
)

// saveCommands saves which commands an agent's harness takes, as payload says.
func saveCommands(ctx context.Context, c *sql.Conn, k child, payload []byte) error {
	var harness, had string
	if err := c.QueryRowContext(ctx, `SELECT s.harness,coalesce(a.list,'[]') FROM box_starts s LEFT JOIN codex_lists a USING(box,agent)
		WHERE s.box=? AND s.job=?`, k.Box, k.Job).Scan(&harness, &had); err != nil {
		return err
	}
	table := "agent_commands"
	if harness == "codex" {
		table = "codex_lists"
		var old []codex.SlashCommand
		var now struct {
			Commands []codex.SlashCommand `json:"commands"`
		}
		if err := errors.Join(json.Unmarshal([]byte(had), &old), json.Unmarshal(payload, &now)); err != nil {
			return err
		}
		now.Commands = codex.KeepGone(old, now.Commands)
		payload, _ = json.Marshal(now)
	}
	err := changeOne(ctx, c, `INSERT OR REPLACE INTO `+table+`(box,agent,list)
		SELECT box,agent,coalesce(CAST(?3 AS TEXT)->'commands','[]') FROM box_starts WHERE box=?1 AND job=?2`, k.Box, k.Job, payload)
	if err != nil || harness != "codex" {
		return err
	}
	return settleHeld(ctx, c, k.Box, k.Job)
}

// AgentCommands is what an agent's harness said last that it takes as commands, in
// its order. It is empty if the harness has said none.
//
// An agent that began under a hub from before agent_commands has no row until its
// list changes. Its answer to Initialize was saved with the names alone. Once no
// such agent runs any more, this can go, with SlashCommand's UnmarshalJSON.
func (m *Manager) AgentCommands(ctx context.Context, box, agent string) (list []adapter.SlashCommand, err error) {
	var harness, said string
	err = m.store.DB.QueryRowContext(ctx, `SELECT d.harness,coalesce(x.list,c.list,
		(SELECT CAST(e.payload AS TEXT)->'commands' FROM box_requests r
			JOIN box_events e INDEXED BY box_event_match ON e.box=r.box AND e.matched_hub_id=r.hub_id
			WHERE r.box=d.box AND r.source='hub' AND r.request_key='init:'||d.job AND e.kind='control_ok'), '[]')
		FROM box_drivers d LEFT JOIN agent_commands c USING(box,agent) LEFT JOIN codex_lists x USING(box,agent)
		WHERE d.box=? AND d.agent=?`, box, agent).Scan(&harness, &said)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoAgent
	}
	if err == nil {
		err = json.Unmarshal([]byte(said), &list)
	}
	if usual := codecs[harness].commands; err == nil && len(list) == 0 && usual != nil {
		b, _ := json.Marshal(usual())
		err = json.Unmarshal(b, &list)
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

// commandBegan saves which command of the user's began a turn, if a receipt says so.
func commandBegan(ctx context.Context, c *sql.Conn, k child, e event) error {
	var said struct{ Command string }
	if json.Unmarshal(e.Payload, &said); said.Command == "" || e.Turn == "" {
		return nil
	}
	return changeOne(ctx, c, `INSERT OR REPLACE INTO codex_commands(box,agent,turn,line,command)
		SELECT box,agent,?3,?4,?5 FROM box_starts WHERE box=?1 AND job=?2`, k.Box, k.Job, e.Turn, e.Correlation, said.Command)
}

// begunBy has the turns of a Codex agent that commands of the user's began.
func (m *Manager) begunBy(ctx context.Context, k viewKey) (map[string]codex.Begun, error) {
	rows, err := m.store.DB.QueryContext(ctx, "SELECT turn,line,command FROM codex_commands WHERE box=? AND agent=?", k.box, k.agent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := map[string]codex.Begun{}
	for rows.Next() {
		var turn string
		var b codex.Begun
		if err := rows.Scan(&turn, &b.Line, &b.Command); err != nil {
			return nil, err
		}
		all[turn] = b
	}
	return all, rows.Err()
}
