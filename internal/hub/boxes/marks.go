package boxes

// Which of a conversation's user messages an agent wrote. In Claude Code's file
// an agent's message is a prompt like any other, and the box writes that file,
// so what a row says of itself isn't enough: the hub's records say what agents
// sent (api.md §2.9, "Conversations").

import (
	"bytes"
	"context"
	"log"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// headingStart begins noclip's line above an agent's text.
const headingStart = "[noclip] Not from the user. From "

type sender struct{ agent, name string }

// markAgents sets From on the user messages that aren't all the user's. In
// doubt it marks: the user's words shown as mixed do no harm, an agent's shown
// as the user's do. It changes only what a copy of an entry may change.
func (m *Manager) markAgents(k viewKey, entries []conv.Entry) {
	var said []*transcript.UserMsg
	for _, e := range entries {
		for _, event := range e.Events {
			if event.User != nil {
				said = append(said, event.User)
			}
		}
	}
	if len(said) == 0 {
		return
	}
	// Read after the entries: a line is saved as dispatched before its box gets
	// it, so whatever they hold is here.
	ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
	defer cancel()
	sent, err := m.agentLines(ctx, k.box)
	if err != nil {
		log.Printf("box %s: agent %s: who wrote its messages: %v", k.box, k.agent, err)
	}
	for _, u := range said {
		// A row joined from several prompts names them all, and is filed under
		// the last one's ID.
		agents := err != nil
		for _, id := range u.Sends {
			_, ok := sent[id]
			agents = agents || ok
		}
		switch {
		case agents:
			u.From = &transcript.From{}
			if len(u.Sends) != 1 || len(u.Images) > 0 {
				break
			}
			if by, ok := sent[u.Sends[0]]; ok {
				if text, ok := underHeading(u.Text, by.agent); ok {
					u.From.Agent, u.From.Name, u.Text = by.agent, by.name, text
				}
			}
		// A list of joined prompts could miss one. An agent's text still
		// carries the heading, which a user can type too.
		case len(sent) > 0 && strings.Contains(u.Text, headingStart) && !m.usersOwn(ctx, k.box, u):
			u.From = &transcript.From{}
		}
	}
}

// agentLines gives, by line ID, who sent each of the agents' messages that a
// box was given. It isn't only those sent to the agent whose conversation this
// is, as a session can go on under another.
func (m *Manager) agentLines(ctx context.Context, box string) (map[string]sender, error) {
	rows, err := m.store.DB.QueryContext(ctx, `SELECT r.line_id,substr(s.device_id,?2),
		coalesce((SELECT max(name) FROM box_drivers WHERE box=s.box AND agent=substr(s.device_id,?2)),'')
		FROM box_sends s JOIN box_requests r USING(box,hub_id)
		WHERE s.device_id>=?3 AND s.device_id<?4 AND s.box=?1
		AND r.state='dispatched' AND r.line_id IS NOT NULL`,
		box, len(agentSource)+1, agentSource, agentSource[:len(agentSource)-1]+";")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sent := map[string]sender{}
	for rows.Next() {
		var line string
		var by sender
		if err := rows.Scan(&line, &by.agent, &by.name); err != nil {
			return nil, err
		}
		sent[line] = by
	}
	return sent, rows.Err()
}

// usersOwn says whether a message is exactly one that the user sent, by the
// digest that the records keep of it.
func (m *Manager) usersOwn(ctx context.Context, box string, u *transcript.UserMsg) bool {
	if len(u.Sends) != 1 || len(u.Images) > 0 {
		return false
	}
	var sum []byte
	err := m.store.DB.QueryRowContext(ctx, `SELECT body_sha FROM box_requests
		WHERE box=? AND line_id=? AND kind='message' AND source NOT GLOB ?`,
		box, u.Sends[0], agentSource+"*").Scan(&sum)
	return err == nil && bytes.Equal(sum, promptDigest([]promptBlock{{Kind: "text", Data: []byte(u.Text)}}))
}

// underHeading is what an agent's message says, without noclip's line naming it.
func underHeading(text, agent string) (string, bool) {
	line, said, found := strings.Cut(text, "\n\n")
	after, headed := strings.CutPrefix(line, headingStart)
	_, after, _ = strings.Cut(after, ", ") // past how the two stand to each other
	return said, found && headed && (after == agent+"." || strings.HasPrefix(after, agent+`, named "`))
}
