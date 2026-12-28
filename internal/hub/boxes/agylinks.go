package boxes

// Which rows of an Antigravity conversation are the messages that the hub sent. The file doesn't
// say. But what the agent's process tells of while it works on a message is in one turn of the
// file with that message's row. So the hub keeps the first step or call after each write, and
// finds the row by it.

import (
	"context"
	"database/sql"
	"log"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// agyBegan keeps what live, some frames within an open turn, says of the turn's message: a step or
// call to find its row by, as long as that isn't found, or that the question it answers took it.
func agyBegan(ctx context.Context, c *sql.Conn, k child, turn string, live []claude.Live) error {
	at := agy.Began(live)
	if at == (agy.Evidence{}) {
		return nil
	}
	w := input{child: k}
	err := c.QueryRowContext(ctx, `UPDATE agy_prompts SET message=CASE WHEN answer IS NULL THEN nullif(?4,'') END,
			call=CASE WHEN answer IS NULL THEN nullif(?5,'') ELSE answer END
		WHERE box=?1 AND hub_id=(SELECT hub_id FROM box_requests WHERE box=?1 AND job=?2 AND line_id=?3)
		AND line IS NULL AND CASE WHEN answer IS NULL THEN ?4||?5<>'' ELSE answer=?6 AND call IS NULL END
		RETURNING hub_id,(SELECT request_key FROM box_requests r WHERE r.box=?1 AND r.hub_id=agy_prompts.hub_id)`,
		k.Box, k.Job, turn, at.Message, at.Call, at.Answered).Scan(&w.HubID, &w.Key)
	if err == sql.ErrNoRows {
		return nil
	} else if err != nil || at.Answered == "" {
		return err
	}
	return sendChanged(ctx, c, w, "")
}

// unlinked is the message of a run whose row is to be looked for, the one written last, and what it
// is to be found by. Else it is empty. An answer to a question goes ahead of older messages.
const unlinked = `CASE WHEN s.harness='agy' THEN coalesce((SELECT CASE WHEN a.line IS NULL AND a.answer IS NULL THEN a.hub_id||' '||coalesce(a.message,a.call) END
	FROM box_inputs i CROSS JOIN box_requests r USING(box,source,request_key) CROSS JOIN agy_prompts a USING(box,hub_id)
	WHERE (i.box,i.instance,i.process)=(s.box,s.instance,s.process) ORDER BY i.input_id DESC LIMIT 1),'') ELSE '' END`

// link looks beside the loop for the row of an agent's last message, once for each step or call
// that may lead to it, and once more when the turn is over.
func (x *liveLoop) link(ctx context.Context, a *liveAgent) {
	look := a.unlinked
	if look != "" && !a.turn {
		look += " over"
	}
	if was, _ := x.linked.Swap(a.Run, look); look == "" || was == look {
		return
	}
	x.beside.Go(func() {
		found, err := x.linkPrompt(ctx, a)
		if err != nil && ctx.Err() == nil {
			log.Printf("box %s: agent %s: the row of message %s: %v", a.child.Box, a.Agent, look, err)
		} else if found {
			x.m.Wake(x.local.id)
		}
	})
}

func (r *router) linkPrompt(ctx context.Context, a *liveAgent) (found bool, err error) {
	from := agy.Source{Session: a.session, Running: true}
	w := input{child: a.child}
	id, _, _ := strings.Cut(a.unlinked, " ")
	var line, message, call string
	err = r.local.db.DB.QueryRowContext(ctx, `SELECT a.hub_id,r.request_key,r.line_id,coalesce(a.message,''),coalesce(a.call,''),(SELECT home FROM boxes WHERE id=a.box)
		FROM agy_prompts a JOIN box_requests r USING(box,hub_id) WHERE a.box=? AND a.hub_id=CAST(? AS INTEGER) AND a.line IS NULL`,
		w.Box, id).Scan(&w.HubID, &w.Key, &line, &message, &call, &from.Home)
	if err == sql.ErrNoRows { // found meanwhile
		return false, nil
	} else if err != nil {
		return false, err
	}
	l, err := from.Resolve(ctx, line, message, call)
	if err != nil || l.Line == "" {
		return false, err
	}
	return found, r.local.db.Tx(ctx, func(c *sql.Conn) error {
		// Late output of an earlier turn leads to that one's message, which is further up.
		done, err := c.ExecContext(ctx, `UPDATE agy_prompts SET session=?3,trajectory=?4,turn=?5,idx=?6,key=?7,line=?8
			WHERE box=?1 AND hub_id=?2 AND line IS NULL AND NOT EXISTS (SELECT 1 FROM agy_prompts o
				WHERE o.box=?1 AND o.session=?3 AND o.trajectory=?4 AND o.idx>=?6)`,
			w.Box, w.HubID, a.session, l.Trajectory, l.Turn, l.Idx, l.Key, l.Line)
		if err != nil {
			return err
		}
		n, err := done.RowsAffected()
		if found = n > 0; err != nil || !found {
			return err
		}
		return sendChanged(ctx, c, w, "")
	})
}

// agyRefused is what noclip refused of an agent's calls, by the call.
func (m *Manager) agyRefused(ctx context.Context, k viewKey) (map[string]agy.Refused, error) {
	rows, err := m.store.DB.QueryContext(ctx, refusedOf, k.box, k.agent, "agy")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := make(map[string]agy.Refused)
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		if call, r := agy.ReadRefused(payload); call != "" {
			all[call] = r
		}
	}
	return all, rows.Err()
}

// agyLinks are the rows of a session that the hub knows, by their steps.
func (m *Manager) agyLinks(ctx context.Context, box, session string) (map[int64]agy.Link, error) {
	rows, err := m.store.DB.QueryContext(ctx, "SELECT idx,trajectory,turn,key,line FROM agy_prompts WHERE box=? AND session=? AND idx IS NOT NULL", box, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	links := make(map[int64]agy.Link)
	for rows.Next() {
		var l agy.Link
		if err := rows.Scan(&l.Idx, &l.Trajectory, &l.Turn, &l.Key, &l.Line); err != nil {
			return nil, err
		}
		links[l.Idx] = l
	}
	return links, rows.Err()
}
