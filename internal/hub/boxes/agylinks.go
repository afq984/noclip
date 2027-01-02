package boxes

// Which rows of an Antigravity conversation are the messages that the hub sent. The file doesn't
// say. But what the agent's process tells of while it works on a message is in one turn of the
// file with that message's row. So the hub keeps a step or call that came after each write, and
// finds the row by it. That can be late output of an earlier turn, whose message is further up: the
// row is above what the file had at the write. A turn can also end with nothing that leads to its
// message, as at an error. Then it is the only message that came into the file before the next was
// written, and has the words that were sent: a terminal can write there too.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
)

// agyAbove is the last step in the file of an agent whose message w may be written next, including a steer.
// It's null if that can't be read, which holds the message up only briefly.
func (r *router) agyAbove(ctx context.Context, w input) (above sql.NullInt64) {
	from := agy.Source{Place: r.place(), Running: true}
	err := r.local.db.DB.QueryRowContext(ctx, `SELECT s.session FROM box_drivers d JOIN box_starts s USING(box,job)
		WHERE d.box=? AND d.job=? AND s.harness='agy' AND s.session<>''`, w.Box, w.Job).Scan(&from.Session)
	if err != nil {
		return above
	}
	ctx, cancel := context.WithTimeout(ctx, agyLook)
	defer cancel()
	above.Int64, err = from.End(ctx)
	above.Valid = err == nil
	return above
}

const agyLook = time.Second

// linkAgain is how long a file that couldn't be read is left alone.
const linkAgain = time.Second

// agyBegan keeps what live, some frames within an open turn, says of the turn's message: a step or
// call to find its row by, as long as that isn't found, or that the question it answers took it.
func agyBegan(ctx context.Context, c *sql.Conn, k child, turn string, live []adapter.Live) error {
	var above int64
	err := c.QueryRowContext(ctx, `SELECT coalesce(a.above,-1) FROM box_requests r JOIN agy_prompts a USING(box,hub_id)
		WHERE r.box=? AND r.job=? AND r.line_id=? AND a.line IS NULL`, k.Box, k.Job, turn).Scan(&above)
	if err == sql.ErrNoRows {
		return nil
	} else if err != nil {
		return err
	}
	at := agy.Began(live, above)
	if at == (agy.Evidence{}) {
		return nil
	}
	w := input{child: k}
	err = c.QueryRowContext(ctx, `UPDATE agy_prompts SET message=CASE WHEN answer IS NULL THEN nullif(?4,'') END,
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

// unlinked are the messages of a run whose rows are to be looked for, of the last eight written, as the
// next can be written in the pass that sees a turn's end. A line for each has the message, what it is
// to be found by, if anything, and whether its turn is over. An answer to a question has no row.
const unlinked = `CASE WHEN s.harness='agy' THEN coalesce((SELECT group_concat(look,char(10)) FROM
	(SELECT CASE WHEN a.line IS NULL THEN a.hub_id||' '||CASE WHEN r.line_id IS
		(SELECT turn FROM box_drivers d WHERE d.box=s.box AND d.agent=s.agent AND d.job=s.job)
		THEN coalesce(a.message,a.call) ELSE coalesce(a.message,a.call,'')||' over' END END look
	FROM box_inputs i CROSS JOIN box_requests r USING(box,source,request_key) CROSS JOIN agy_prompts a USING(box,hub_id)
	WHERE (i.box,i.instance,i.process)=(s.box,s.instance,s.process) AND a.answer IS NULL ORDER BY i.input_id DESC LIMIT 8)),'') ELSE '' END`

// link looks beside the loop for the rows of an agent's last messages, once for each step or call
// that may lead to one, and once more when its turn is over. Where the file can't be read, a later
// pass looks again, for as long as the message is one of the last.
func (x *liveLoop) link(ctx context.Context, a *liveAgent) {
	for look := range strings.SplitSeq(a.unlinked, "\n") {
		if look == "" {
			continue
		}
		key := a.Run + " " + look
		// A superseded prompt may only reach the file when the tool finishes.
		if !a.turn {
			key += " idle"
		}
		if _, looked := x.linked.LoadOrStore(key, true); looked {
			continue
		}
		x.beside.Go(func() {
			found, err := x.linkPrompt(ctx, a, look)
			if err != nil && ctx.Err() == nil {
				if _, logged := x.stuck.LoadOrStore(key, true); !logged {
					log.Printf("box %s: agent %s: the row of message %s: %v", a.child.Box, a.Agent, look, err)
				}
				select {
				case <-time.After(linkAgain):
					x.linked.Delete(key)
				case <-ctx.Done():
				}
			} else if found {
				x.m.Wake(x.local.id)
			}
		})
	}
}

func (r *router) linkPrompt(ctx context.Context, a *liveAgent, look string) (found bool, err error) {
	from := agy.Source{Place: r.place(), Session: a.session, Running: true}
	w := input{child: a.child}
	id, _, _ := strings.Cut(look, " ")
	var message, call string
	var words []byte
	var above sql.NullInt64
	var shared bool
	err = r.local.db.DB.QueryRowContext(ctx, `SELECT a.hub_id,r.request_key,r.line_id,a.words,coalesce(a.message,''),coalesce(a.call,''),a.above,
		coalesce((SELECT n.above IS a.above FROM box_inputs j CROSS JOIN box_requests q USING(box,source,request_key)
			CROSS JOIN agy_prompts n USING(box,hub_id)
			WHERE (j.box,j.instance,j.process)=(i.box,i.instance,i.process) AND j.input_id<i.input_id AND n.answer IS NULL
			ORDER BY j.input_id DESC LIMIT 1),0)
		FROM agy_prompts a JOIN box_requests r USING(box,hub_id) JOIN box_inputs i USING(box,source,request_key)
		WHERE a.box=? AND a.hub_id=CAST(? AS INTEGER) AND a.line IS NULL`,
		w.Box, id).Scan(&w.HubID, &w.Key, &w.LineID, &words, &message, &call, &above, &shared)
	if err == sql.ErrNoRows { // found meanwhile
		return false, nil
	} else if err != nil {
		return false, err
	}
	// Output from the preceding prompt can arrive after this write. Even
	// identical words cannot distinguish steers that share a file position.
	var l agy.Link
	if !shared {
		l, err = from.Resolve(ctx, w.LineID, message, call)
		if len(words) > 0 && !bytes.Equal(l.Words[:], words) {
			l = agy.Link{}
		}
	}
	if err == nil && strings.HasSuffix(look, " over") && above.Valid && (l.Line == "" || l.Idx <= above.Int64) {
		l, err = r.onlyPrompt(ctx, w, from, above.Int64, words, shared)
	}
	if err != nil || l.Line == "" {
		return false, err
	}
	return found, r.local.db.Tx(ctx, func(c *sql.Conn) error {
		// The table wants something that the row was found by: itself, if nothing led to it.
		done, err := c.ExecContext(ctx, `UPDATE agy_prompts SET session=?3,trajectory=?4,turn=?5,idx=?6,key=?7,line=?8,
			message=CASE WHEN call IS NULL THEN coalesce(message,'step-'||?6) END
			WHERE box=?1 AND hub_id=?2 AND line IS NULL AND ?6>coalesce(above,-1)
			AND NOT EXISTS (SELECT 1 FROM agy_prompts used WHERE used.box=?1 AND used.session=?3 AND used.trajectory=?4 AND used.idx=?6)`,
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

// nextAbove is the last step that the file had when the run's next message after one was written, as
// agyAbove read it.
const nextAbove = `SELECT n.above FROM box_inputs i JOIN box_requests r USING(box,source,request_key) JOIN agy_prompts n USING(box,hub_id)
	WHERE (i.box,i.instance,i.process)=(?1,?2,?3) AND i.input_id>(SELECT input_id FROM box_requests JOIN box_inputs USING(box,source,request_key)
		WHERE box=?1 AND hub_id=?4) ORDER BY i.input_id LIMIT 1`

// onlyPrompt is the row of w, whose turn is over, if no other message came into the file between it
// and the run's next one, and it has the words that were written. A Link without a line is none.
func (r *router) onlyPrompt(ctx context.Context, w input, from agy.Source, above int64, words []byte, shared bool) (l agy.Link, err error) {
	all, err := from.Prompts(ctx, above)
	if err != nil {
		return l, err
	}
	// Asked after the read, so that a message written meanwhile is in neither.
	if shared {
		return r.sharedPrompts(ctx, w, above, all)
	}
	var next sql.NullInt64
	err = r.local.db.DB.QueryRowContext(ctx, nextAbove, w.Box, w.Instance, w.Process, w.HubID).Scan(&next)
	if err == nil && next.Valid && next.Int64 == above {
		return r.sharedPrompts(ctx, w, above, all)
	}
	if err == nil {
		all = slices.DeleteFunc(all, func(p agy.Prompt) bool { return !next.Valid || p.Idx > next.Int64 })
	} else if err != sql.ErrNoRows {
		return l, err
	}
	if len(all) != 1 {
		return l, nil
	}
	if sum := sha256.Sum256([]byte(all[0].Text)); bytes.Equal(sum[:], words) {
		l, l.Line = all[0].Link, w.LineID
	}
	return l, nil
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

// Only guess at the last two messages while looking for definitive links.
const notLinked = `SELECT r.line_id,a.above,a.words FROM box_drivers d JOIN box_starts s USING(box,job) CROSS JOIN agy_prompts a ON a.box=s.box AND a.hub_id IN
		(SELECT p.hub_id FROM box_inputs i CROSS JOIN box_requests q USING(box,source,request_key) CROSS JOIN agy_prompts p USING(box,hub_id)
		WHERE (i.box,i.instance,i.process)=(s.box,s.instance,s.process) AND p.answer IS NULL ORDER BY i.input_id DESC LIMIT 2)
	CROSS JOIN box_requests r ON r.box=a.box AND r.hub_id=a.hub_id
	WHERE d.box=? AND d.agent=? AND s.session=? AND a.line IS NULL AND a.above IS NOT NULL AND a.words IS NOT NULL ORDER BY a.hub_id`

// agyLinks are the rows of an agent's session that the hub knows, by their steps, and what may have
// led to others.
func (m *Manager) agyLinks(ctx context.Context, k viewKey, session string) (map[int64]agy.Link, []agy.Sent, error) {
	// First, as what is found meanwhile is then in both.
	sent, err := m.agySent(ctx, k, session)
	if err != nil {
		return nil, nil, err
	}
	rows, err := m.store.DB.QueryContext(ctx, "SELECT idx,trajectory,turn,key,line FROM agy_prompts WHERE box=? AND session=? AND idx IS NOT NULL", k.box, session)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	links := make(map[int64]agy.Link)
	for rows.Next() {
		var l agy.Link
		if err := rows.Scan(&l.Idx, &l.Trajectory, &l.Turn, &l.Key, &l.Line); err != nil {
			return nil, nil, err
		}
		links[l.Idx] = l
	}
	return links, sent, rows.Err()
}

func (m *Manager) agySent(ctx context.Context, k viewKey, session string) (sent []agy.Sent, err error) {
	rows, err := m.store.DB.QueryContext(ctx, notLinked, k.box, k.agent, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s agy.Sent
		var words []byte
		if err := rows.Scan(&s.Line, &s.Above, &words); err != nil {
			return nil, err
		}
		copy(s.Words[:], words)
		sent = append(sent, s)
	}
	return sent, rows.Err()
}

// Consecutive steers during a command can share the same file position.
// Only accept the group if its size, order and every message agree, with
// a superseded reply between each pair. Both sequences are newest first.
func (r *router) sharedPrompts(ctx context.Context, w input, above int64, all []agy.Prompt) (l agy.Link, err error) {
	rows, err := r.local.db.DB.QueryContext(ctx, `SELECT a.above,a.words,a.hub_id,
		EXISTS (SELECT 1 FROM box_events e WHERE e.box=a.box AND e.matched_hub_id=a.hub_id AND e.kind='result' AND e.decision='recorded')
		FROM box_inputs i CROSS JOIN box_requests r USING(box,source,request_key) CROSS JOIN agy_prompts a USING(box,hub_id)
		WHERE (i.box,i.instance,i.process)=(?,?,?) ORDER BY i.input_id DESC LIMIT 9`, w.Box, w.Instance, w.Process)
	if err != nil {
		return l, err
	}
	defer rows.Close()
	n, seen := 0, 0
	for rows.Next() {
		seen++
		var pos sql.NullInt64
		var words []byte
		var id uint64
		var earlier bool
		if err := rows.Scan(&pos, &words, &id, &earlier); err != nil {
			return agy.Link{}, err
		}
		if !pos.Valid || pos.Int64 != above {
			if n != 0 {
				break
			}
			// A later group may already be in the file. Its first write
			// bounds the rows that can belong to this group.
			if !pos.Valid || pos.Int64 < above {
				return agy.Link{}, nil
			}
			for len(all) > 0 && all[0].Idx > pos.Int64 {
				all = all[1:]
			}
			continue
		}
		// The ninth input is only a boundary check. A group extending
		// beyond the eight candidates might have more rows still to come.
		if n >= len(all) || seen == 9 || n > 0 && !earlier {
			return agy.Link{}, nil
		}
		sum := sha256.Sum256([]byte(all[n].Text))
		if !bytes.Equal(sum[:], words) {
			return agy.Link{}, nil
		}
		if id == w.HubID {
			l, l.Line = all[n].Link, w.LineID
		}
		n++
	}
	if n != len(all) {
		return agy.Link{}, rows.Err()
	}
	return l, rows.Err()
}
