package channel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
)

const sweepBatch = 128

const expireDeliveries = `UPDATE deliveries SET state='expired',claim=NULL,lease_until=NULL
	WHERE (msg,recipient) IN (SELECT msg,recipient FROM deliveries
	WHERE recipient!='owner' AND state IN ('queued','claimed') AND expires_at<=? ORDER BY expires_at LIMIT ?) RETURNING msg`
const releaseClaims = `UPDATE deliveries SET state='queued',claim=NULL,lease_until=NULL,attempts=attempts+1
	WHERE (msg,recipient) IN (SELECT msg,recipient FROM deliveries
	WHERE state='claimed' AND lease_until<=? ORDER BY lease_until LIMIT ?)`

func maintain(ctx context.Context, db *sql.Conn, now int64) error {
	if err := finishDeliveries(ctx, db, now, expireDeliveries, now, sweepBatch); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, releaseClaims, now, sweepBatch); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `UPDATE messages SET question=json_set(question,'$.state','expired')
		WHERE version>0 AND expires_at<=? AND json_extract(question,'$.state')='open'`, now)
	return err
}

func finishDeliveries(ctx context.Context, db *sql.Conn, now int64, query string, args ...any) error {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err = db.ExecContext(ctx, `UPDATE messages SET body=NULL,wiped_at=? WHERE id=? AND version=0 AND body IS NOT NULL`, now, id); err != nil {
			return err
		}
	}
	return nil
}

func (c *Channel) Sweep(ctx context.Context) error {
	now := c.now().UnixMilli()
	var ids []string
	err := c.store.Tx(ctx, func(db *sql.Conn) error {
		if err := maintain(ctx, db, now); err != nil {
			return err
		}
		var err error
		ids, err = c.sweepBlobs(ctx, db, now)
		return err
	})
	if err == nil {
		c.removeBlobs(ids)
		if c.swept != nil && len(ids) > 0 {
			c.swept(ids)
		}
	}
	return err
}

func (c *Channel) Retain(ctx context.Context) error {
	now := c.now()
	return c.store.Tx(ctx, func(db *sql.Conn) error {
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`UPDATE messages SET cid=NULL WHERE version=0 AND cid IS NOT NULL AND created_at<=?`, []any{now.Add(-day).UnixMilli()}},
			{`UPDATE messages SET body=NULL,wiped_at=? WHERE version=0 AND body IS NOT NULL AND id IN
				(SELECT msg FROM deliveries WHERE state='read' AND read_at<=?)`,
				[]any{now.UnixMilli(), now.Add(-time.Duration(c.limits.BodyDays) * day).UnixMilli()}},
			{`UPDATE messages SET reply_to=NULL WHERE reply_to IN (SELECT id FROM messages WHERE version=0 AND created_at<=?)`, []any{now.Add(-90 * day).UnixMilli()}},
			{`DELETE FROM deliveries WHERE msg IN (SELECT id FROM messages WHERE version=0 AND created_at<=?)`, []any{now.Add(-90 * day).UnixMilli()}},
			{`DELETE FROM messages WHERE version=0 AND created_at<=?`, []any{now.Add(-90 * day).UnixMilli()}},
			{`DELETE FROM threads WHERE id NOT IN (SELECT thread FROM messages)`, nil},
		} {
			if _, err := db.ExecContext(ctx, q.sql, q.args...); err != nil {
				return err
			}
		}
		return nil
	})
}

func (c *Channel) Gone(ctx context.Context, a hub.AgentRef) error {
	return c.store.Tx(ctx, func(db *sql.Conn) error {
		if err := closeQuestions(ctx, db, Principal(a), "agent_gone"); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM chat_switch WHERE machine=? AND terminal=?`, a.M, a.Term); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM channel_sessions WHERE principal=?`, Principal(a)); err != nil {
			return err
		}
		return finishDeliveries(ctx, db, c.now().UnixMilli(), `UPDATE deliveries
			SET state='failed',reason='agent_gone',claim=NULL,lease_until=NULL
			WHERE recipient=? AND state IN ('queued','claimed') RETURNING msg`, Principal(a))
	})
}

type claimedError struct{ until int64 }

func (e *claimedError) Error() string { return "message still claimed" }

// Pending deliveries from before the machine boundary may still be on disk.
// A matching prefix must be followed by a terminal ID, with no further slash.
const sameMachineOrOwner = `(sender='owner' OR (instr(sender,?)=1 AND instr(substr(sender,length(?)+1),'/')=0))`

func unreadCount(ctx context.Context, db *sql.Conn, recipient string, now int64) (int, error) {
	var count int
	prefix := principalPrefix(recipient)
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM deliveries JOIN messages ON id=msg
		WHERE recipient=? AND state IN ('queued','claimed') AND deliveries.expires_at>? AND `+sameMachineOrOwner,
		recipient, now, prefix, prefix).Scan(&count)
	return count, err
}

func unreadQuery(a hub.AgentRef, filter Filter, now int64) (string, []any) {
	query := ` FROM deliveries JOIN messages ON id=msg WHERE recipient=? AND state IN ('queued','claimed')
		AND deliveries.expires_at>? AND deleted_at IS NULL AND ` + sameMachineOrOwner
	prefix := agentPrefix(a.M)
	args := []any{Principal(a), now, prefix, prefix}
	if filter.Process != nil {
		query += ` AND (sender!='owner' OR EXISTS (SELECT 1 FROM threads t WHERE t.id=messages.thread AND t.owner_boot=? AND t.owner_pid=? AND t.owner_start=?))`
		args = append(args, filter.Process.boot, filter.Process.pid, filter.Process.start)
	}
	for _, f := range []struct{ col, value string }{{"thread", filter.Thread}, {"sender", filter.From}, {"id", filter.Msg}, {"reply_to", filter.ReplyTo}} {
		if f.value != "" {
			query += " AND " + f.col + "=?"
			args = append(args, f.value)
		}
	}
	return query, args
}

// nextPull uses a read-only query so idle waiters leave the write lane alone.
func (c *Channel) nextPull(ctx context.Context, a hub.AgentRef, filter Filter) (sql.NullInt64, error) {
	query, args := unreadQuery(a, filter, c.now().UnixMilli())
	var when sql.NullInt64
	err := c.store.DB.QueryRowContext(ctx, `SELECT min(CASE WHEN state='queued' THEN 0 ELSE lease_until END)`+query, args...).Scan(&when)
	return when, err
}

func (c *Channel) interruptMessages(ctx context.Context, a hub.AgentRef, filter Filter, seen, pending map[string]bool) ([]agentwire.InterruptMessage, error) {
	query, args := unreadQuery(a, Filter{Process: filter.Process}, c.now().UnixMilli())
	query = `SELECT id,sender,sender_label,thread,body_bytes` + query +
		` AND ((?<>'' AND thread<>?) OR (?<>'' AND sender<>?)) ORDER BY created_at,CASE WHEN sender='owner' THEN messages.rowid END,id`
	rows, err := c.store.DB.QueryContext(ctx, query, append(args, filter.Thread, filter.Thread, filter.From, filter.From)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var msgs []agentwire.InterruptMessage
	for rows.Next() {
		var m agentwire.InterruptMessage
		if err := rows.Scan(&m.Msg, &m.From, &m.FromLabel, &m.Thread, &m.Bytes); err != nil {
			return nil, err
		}
		if !seen[m.Msg] && !pending[m.Msg] {
			msgs = append(msgs, m)
		}
	}
	return msgs, rows.Err()
}

func (c *Channel) Pull(ctx context.Context, a hub.AgentRef, filter Filter) (Pull, error) {
	return c.pull(ctx, a, filter, nil)
}

func (c *Channel) pullWait(ctx context.Context, agent hub.Agent, filter Filter) (Pull, error) {
	return c.pull(ctx, ref(agent), filter, &agent)
}

func (c *Channel) pull(ctx context.Context, a hub.AgentRef, filter Filter, waiter *hub.Agent) (Pull, error) {
	out := Pull{Msgs: []Msg{}}
	now := c.now().UnixMilli()
	p := Principal(a)
	err := c.store.Tx(ctx, func(db *sql.Conn) error {
		if filter.Msg != "" {
			var sender, state string
			var until sql.NullInt64
			var expires int64
			err := db.QueryRowContext(ctx, `SELECT sender,state,lease_until,deliveries.expires_at
				FROM deliveries JOIN messages ON id=msg WHERE msg=? AND recipient=?`, filter.Msg, p).Scan(&sender, &state, &until, &expires)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				return refuse("not_found")
			case err != nil:
				return err
			case sender != Owner && principalPrefix(sender) != agentPrefix(a.M):
				return refuse("other_machine")
			case state == "read":
				return &Refusal{"wiped", "already read; the text is in your earlier tool output"}
			case expires <= now || (state != "queued" && state != "claimed"):
				return refuse("not_found")
			case state == "claimed" && until.Int64 > now:
				return &claimedError{until.Int64}
			}
		}
		query, args := unreadQuery(a, filter, now)
		query = `SELECT id,thread,seq,sender,sender_label,COALESCE(reply_to,''),auto_reply,created_at,body,body_bytes,question,answer` + query +
			` AND (state='queued' OR lease_until<=?)`
		args = append(args, now)
		query += " ORDER BY created_at,CASE WHEN sender='owner' THEN messages.rowid END,id"
		if filter.One {
			query += " LIMIT 1"
		}
		rows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		budget := filter.Budget
		for rows.Next() {
			var m Msg
			var n int
			var q, a []byte
			if err = rows.Scan(&m.Msg, &m.Thread, &m.Seq, &m.From, &m.FromLabel, &m.ReplyTo, &m.AutoReply, &m.CreatedAt, &m.Body, &n, &q, &a); err != nil {
				return err
			}
			if !filter.One && n > budget {
				out.More = append(out.More, More{Msg: m.Msg, FromLabel: m.FromLabel, From: m.From, Bytes: n})
				budget = -1
			} else {
				if q != nil {
					if err := json.Unmarshal(q, &m.Question); err != nil {
						return err
					}
				}
				if a != nil {
					if err := json.Unmarshal(a, &m.Answer); err != nil {
						return err
					}
				}
				out.Msgs = append(out.Msgs, m)
				budget -= n
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if len(out.Msgs) == 0 {
			return nil
		}
		for i := range out.Msgs {
			if out.Msgs[i].From == Owner {
				out.Msgs[i].Files, err = chatFiles(ctx, db, out.Msgs[i].Msg)
				if err != nil {
					return err
				}
			}
		}
		if waiter != nil && out.Msgs[0].ReplyTo != "" && out.Msgs[0].From != Owner {
			// A wait pulls one message. Consume the reply before the Stop hook
			// or the asynchronous waiter can see it as unread again.
			id := out.Msgs[0].Msg
			if _, err = db.ExecContext(ctx, `UPDATE deliveries SET state='read',read_at=?,read_conv=?,claim=NULL,lease_until=NULL
				WHERE msg=? AND recipient=?`, now, conv(*waiter), id, p); err != nil {
				return err
			}
			return c.wipeReadBodies(ctx, db, now, []string{id})
		}
		out.Claim = hub.ID("", 16)
		for _, m := range out.Msgs {
			if _, err = db.ExecContext(ctx, `UPDATE deliveries SET state='claimed',claim=?,lease_until=?,attempts=attempts+(state='claimed') WHERE msg=? AND recipient=?`,
				out.Claim, now+lease.Milliseconds(), m.Msg, p); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func (c *Channel) Ack(ctx context.Context, agent hub.Agent, claim string) (int64, error) {
	process, err := boundProcess(ctx, c.store.DB, Principal(ref(agent)))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return c.ack(ctx, agent, process, claim, nil)
}

func (c *Channel) ack(ctx context.Context, agent hub.Agent, process ownerProcess, claim string, slot *agentwire.LastText) (int64, error) {
	now := c.now().UnixMilli()
	readConv := process.conversation(agent)
	if validOwnerSlot(agent, slot) {
		readConv = slot.Key
	} else {
		slot = nil
	}
	var n int64
	err := c.store.Tx(ctx, func(db *sql.Conn) error {
		rows, err := db.QueryContext(ctx, `UPDATE deliveries SET state='read',read_at=?,
			read_conv=CASE WHEN EXISTS (SELECT 1 FROM messages m WHERE m.id=deliveries.msg AND m.version=0)
				THEN ? ELSE ? END,claim=NULL,lease_until=NULL
			WHERE recipient=? AND claim=? AND state='claimed' AND lease_until>? AND expires_at>?
			AND EXISTS (SELECT 1 FROM messages m JOIN threads t ON t.id=m.thread WHERE m.id=deliveries.msg
				AND (m.version=0 OR (t.owner_boot,t.owner_pid,t.owner_start)=(?,?,?)))
			RETURNING msg`, now, conv(agent), readConv, Principal(ref(agent)), claim, now, now, process.boot, process.pid, process.start)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		n = int64(len(ids))
		if readConv != nil && n > 0 {
			list, _ := json.Marshal(ids)
			var slotKey, event any
			if slot != nil {
				slotKey, event = slot.Key, slot.Event
			}
			if _, err := db.ExecContext(ctx, `UPDATE messages SET slot_key=?,slot_event=?,chat_conv=?
				WHERE sender='owner' AND version>0 AND COALESCE(slot_key,'')='' AND id IN (SELECT value FROM json_each(?))`, slotKey, event, readConv, string(list)); err != nil {
				return err
			}
		}
		return c.wipeReadBodies(ctx, db, now, ids)
	})
	return n, err
}

func (c *Channel) wipeReadBodies(ctx context.Context, db *sql.Conn, now int64, ids []string) error {
	if c.limits.BodyDays > 0 {
		return nil
	}
	for _, id := range ids {
		if _, err := db.ExecContext(ctx, `UPDATE messages SET body=NULL,wiped_at=? WHERE id=? AND version=0`, now, id); err != nil {
			return err
		}
	}
	return nil
}

func (c *Channel) AutoReply(ctx context.Context, agent hub.Agent, label string, lastStop int64, body string, live func(string) bool) (string, error) {
	now := c.now().UnixMilli()
	p := Principal(ref(agent))
	recipient := ""
	err := c.store.Tx(ctx, func(db *sql.Conn) error {
		rows, err := db.QueryContext(ctx, `SELECT m.id,m.thread,m.sender FROM messages m JOIN deliveries d ON d.msg=m.id
			WHERE d.recipient=? AND d.state='read' AND d.read_at>=? AND m.version=0 AND m.awaits_reply=1 AND NOT EXISTS (
				SELECT 1 FROM messages r WHERE r.thread=m.thread AND r.sender=? AND r.created_at>=d.read_at
				AND r.seq>m.seq)`, p, max(lastStop, c.started), p)
		if err != nil {
			return err
		}
		defer rows.Close()
		var req Send
		to := ""
		for rows.Next() {
			var candidate Send
			var sender string
			if err = rows.Scan(&candidate.ReplyTo, &candidate.Thread, &sender); err != nil {
				return err
			}
			if principalPrefix(sender) != agentPrefix(agent.M) || live != nil && !live(sender) {
				continue
			}
			if to != "" {
				return nil
			}
			req, to = candidate, sender
		}
		if err = rows.Err(); err != nil || to == "" {
			return err
		}
		unread, err := unreadCount(ctx, db, to, now)
		if err != nil {
			return err
		}
		var sent int
		if err = db.QueryRowContext(ctx, `SELECT count(*) FROM messages WHERE sender=? AND created_at>?`,
			p, now-time.Minute.Milliseconds()).Scan(&sent); err != nil {
			return err
		}
		if unread >= c.limits.Unread || sent >= c.limits.PerMinute {
			return nil
		}
		req.Body = autoBody(body, c.limits.BodyBytes)
		recipient = to
		return c.insert(ctx, db, agent, label, to, "", [32]byte{}, req, true, now, &Sent{})
	})
	return recipient, err
}

func autoBody(body string, limit int) string {
	body = agentwire.CleanAutoBody(body)
	if strings.TrimSpace(body) == "" {
		body = "(no final message)"
	}
	if len(body) <= limit {
		return body
	}
	const suffix = "\n[truncated]"
	if limit <= len(suffix) {
		return suffix[1:min(1+limit, len(suffix))]
	}
	end := limit - len(suffix)
	for body[end]&0xc0 == 0x80 {
		end--
	}
	return body[:end] + suffix
}

func (c *Channel) rung(ctx context.Context, a hub.AgentRef, ids []string) error {
	now := c.now().UnixMilli()
	return c.store.Tx(ctx, func(db *sql.Conn) error {
		for _, id := range ids {
			if _, err := db.ExecContext(ctx, `UPDATE deliveries SET rung_at=?,rings=rings+1 WHERE msg=? AND recipient=?`, now, id, Principal(a)); err != nil {
				return err
			}
		}
		return nil
	})
}
