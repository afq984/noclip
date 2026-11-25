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
	"github.com/afq984/noclip/internal/transcript"
)

type Message struct {
	Msg         string                  `json:"msg"`
	Thread      string                  `json:"thread"`
	Seq         int64                   `json:"seq"`
	Version     int64                   `json:"-"`
	Dir         string                  `json:"dir"`
	Peer        agentwire.Principal     `json:"peer"`
	CreatedAt   int64                   `json:"createdAt"`
	Body        *string                 `json:"body,omitempty"`
	Attachments []agentwire.File        `json:"-"`
	ReplyTo     string                  `json:"replyTo,omitempty"`
	AwaitsReply bool                    `json:"awaitsReply"`
	AutoReply   bool                    `json:"autoReply"`
	Question    *agentwire.ChatQuestion `json:"question,omitempty"`
	Answer      *agentwire.ChatAnswer   `json:"answer,omitempty"`
	Deleted     bool                    `json:"deleted,omitempty"`
	Slot        *agentwire.LastText     `json:"slot,omitempty"`
	SenderConv  string                  `json:"senderConv,omitempty"`
	Delivery    Delivery                `json:"delivery"`
}

type Delivery struct {
	State       string `json:"state"`
	RungAt      int64  `json:"rungAt,omitempty"`
	ReadAt      int64  `json:"readAt,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Cancellable bool   `json:"cancellable"`
}

const selectChat = `SELECT m.id,m.thread,m.seq,m.version,m.sender,t.owner_of,m.sender_label,m.created_at,
	m.body,COALESCE(m.reply_to,''),m.awaits_reply,m.auto_reply,m.question,m.answer,m.deleted_at IS NOT NULL,
	COALESCE(m.slot_key,''),COALESCE(m.slot_event,''),COALESCE(m.sender_conv,''),d.state,COALESCE(d.rung_at,0),COALESCE(d.read_at,0),COALESCE(d.reason,'')
	FROM messages m JOIN threads t ON m.thread=t.id JOIN deliveries d ON d.msg=m.id WHERE m.version>0`

func (c *Channel) list(ctx context.Context, suffix string, args ...any) ([]Message, error) {
	rows, err := c.store.DB.QueryContext(ctx, selectChat+suffix, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Message{}
	for rows.Next() {
		var m Message
		var sender string
		var q, a []byte
		var slot agentwire.LastText
		err := rows.Scan(&m.Msg, &m.Thread, &m.Seq, &m.Version, &sender, &m.Peer.Addr, &m.Peer.Label, &m.CreatedAt,
			&m.Body, &m.ReplyTo, &m.AwaitsReply, &m.AutoReply, &q, &a, &m.Deleted, &slot.Key, &slot.Event,
			&m.SenderConv, &m.Delivery.State, &m.Delivery.RungAt, &m.Delivery.ReadAt, &m.Delivery.Reason)
		if err != nil {
			return nil, err
		}
		m.Peer.Addr = agentwire.Address(m.Peer.Addr)
		m.Dir = "in"
		if sender == Owner {
			m.Dir = "out"
		}
		if slot.Key != "" {
			m.Slot = &slot
		}
		switch m.Delivery.State {
		case "queued", "claimed":
			m.Delivery.Cancellable = m.Dir == "out" && m.Delivery.State == "queued" && m.Delivery.RungAt == 0
			m.Delivery.State = "queued"
			if m.Delivery.RungAt != 0 {
				m.Delivery.State = "delivered"
			}
		}
		if q != nil {
			if err := json.Unmarshal(q, &m.Question); err != nil {
				return nil, err
			}
		}
		if a != nil {
			if err := json.Unmarshal(a, &m.Answer); err != nil {
				return nil, err
			}
		}
		m.escapeDisplay()
		result = append(result, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range result {
		m := &result[i]
		if m.Deleted {
			continue
		}
		m.Attachments, err = chatFiles(ctx, c.store.DB, m.Msg)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (m *Message) escapeDisplay() {
	if m.Body != nil {
		body := agentwire.AskDisplay(*m.Body)
		m.Body = &body
	}
	if q := m.Question; q != nil {
		q.Question = agentwire.AskDisplay(q.Question)
		for i := range q.Options {
			q.Options[i].Label = agentwire.AskDisplay(q.Options[i].Label)
			q.Options[i].Hint = agentwire.AskDisplay(q.Options[i].Hint)
		}
		escapeChatAnswer(q.Answer)
	}
	escapeChatAnswer(m.Answer)
}

func escapeChatAnswer(a *agentwire.ChatAnswer) {
	if a == nil {
		return
	}
	a.Text = agentwire.AskDisplay(a.Text)
	a.By.Name = agentwire.AskDisplay(a.By.Name)
	for i := range a.Labels {
		a.Labels[i] = agentwire.AskDisplay(a.Labels[i])
	}
}

func (c *Channel) Message(ctx context.Context, msg string) (Message, error) {
	rows, err := c.list(ctx, ` AND m.id=?`, msg)
	if err != nil {
		return Message{}, err
	}
	if len(rows) == 0 {
		return Message{}, refuse("not_found")
	}
	return rows[0], nil
}

func (c *Channel) Version(ctx context.Context) (int64, error) {
	var v int64
	err := c.store.DB.QueryRowContext(ctx, `SELECT CAST(v AS INTEGER) FROM meta WHERE k='chat_version'`).Scan(&v)
	return v, err
}

func (c *Channel) Since(ctx context.Context, version int64) ([]Message, bool, error) {
	rows, err := c.list(ctx, ` AND m.version>? ORDER BY m.version LIMIT 501`, version)
	return rows[:min(500, len(rows))], len(rows) > 500, err
}

func (c *Channel) Get(ctx context.Context, ids []string) ([]Message, error) {
	if len(ids) == 0 {
		return []Message{}, nil
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return c.list(ctx, ` AND m.id IN (SELECT value FROM json_each(?)) ORDER BY m.created_at,m.rowid`, string(list))
}

func (c *Channel) History(ctx context.Context, a hub.AgentRef, conv, before string, limit int) ([]Message, bool, error) {
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 50)
	rows, err := c.list(ctx, ` AND t.owner_of=? AND (?='' OR m.sender_conv=? OR d.read_conv=? OR m.slot_key=?)
		AND (?='' OR (m.created_at,m.rowid)<(SELECT created_at,rowid FROM messages WHERE id=?))
		ORDER BY m.created_at DESC,m.rowid DESC LIMIT ?`, Principal(a), conv, conv, conv, conv, before, before, limit+1)
	return rows[:min(limit, len(rows))], len(rows) > limit, err
}

func (c *Channel) Cancel(ctx context.Context, msg string) (Message, error) {
	now := c.now().UnixMilli()
	n, err := c.store.DB.ExecContext(ctx, `UPDATE deliveries SET state='cancelled'
		WHERE msg=? AND state='queued' AND rung_at IS NULL AND expires_at>?
		AND EXISTS (SELECT 1 FROM messages WHERE id=? AND sender='owner' AND version>0 AND deleted_at IS NULL)`, msg, now, msg)
	if err != nil {
		return Message{}, err
	}
	if count, err := n.RowsAffected(); err != nil || count == 0 {
		if err != nil {
			return Message{}, err
		}
		return Message{}, refuse("too_late")
	}
	return c.Message(ctx, msg)
}

func (c *Channel) Seen(ctx context.Context, a hub.AgentRef, upTo string) error {
	_, err := c.store.DB.ExecContext(ctx, `UPDATE deliveries SET state='read',read_at=? WHERE recipient='owner' AND state='queued'
		AND msg IN (SELECT m.id FROM messages m JOIN threads t ON t.id=m.thread
			WHERE t.owner_of=? AND (m.created_at,m.rowid)<=(SELECT created_at,rowid FROM messages WHERE id=? AND version>0 AND thread IN (SELECT id FROM threads WHERE owner_of=?)))`,
		c.now().UnixMilli(), Principal(a), upTo, Principal(a))
	return err
}

type Deleted struct {
	Msg   string
	Peer  string
	Blobs []string
}

func (c *Channel) Delete(ctx context.Context, msg, thread string) ([]Deleted, error) {
	if (msg == "") == (thread == "") {
		return nil, refuse("bad_request")
	}
	result := []Deleted{}
	now := c.now().UnixMilli()
	err := c.store.Tx(ctx, func(db *sql.Conn) error {
		var agent sql.NullString
		var err error
		if msg != "" {
			err = db.QueryRowContext(ctx, `SELECT t.owner_of FROM messages m JOIN threads t ON t.id=m.thread WHERE m.id=?`, msg).Scan(&agent)
		} else {
			err = db.QueryRowContext(ctx, `SELECT owner_of FROM threads WHERE id=?`, thread).Scan(&agent)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return refuse("not_found")
		}
		if err != nil {
			return err
		}
		if !agent.Valid {
			return refuse("bad_request")
		}
		rows, err := db.QueryContext(ctx, `UPDATE messages SET body=NULL,question=NULL,answer=NULL,wiped_at=?,deleted_at=?
			WHERE deleted_at IS NULL AND ((?<>'' AND id=?) OR (?<>'' AND thread=?)) RETURNING id`, now, now, msg, msg, thread, thread)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d := Deleted{Peer: agentwire.Address(agent.String)}
			if err := rows.Scan(&d.Msg); err != nil {
				return err
			}
			result = append(result, d)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for i := range result {
			d := &result[i]
			files, err := chatFiles(ctx, db, d.Msg)
			if err != nil {
				return err
			}
			for _, f := range files {
				d.Blobs = append(d.Blobs, f.Blob)
			}
			for _, q := range []struct {
				text string
				args []any
			}{
				{`UPDATE blobs SET state='deleted',deleted_at=? WHERE id IN (SELECT blob FROM message_blobs WHERE msg=?)`, []any{now, d.Msg}},
				{`DELETE FROM message_blobs WHERE msg=?`, []any{d.Msg}},
				{`UPDATE deliveries SET state='cancelled',claim=NULL,lease_until=NULL
					WHERE msg=? AND state IN ('queued','claimed') AND recipient!='owner'`, []any{d.Msg}},
			} {
				if _, err := db.ExecContext(ctx, q.text, q.args...); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil {
		c.store.ChatCheckpoint()
		for _, d := range result {
			c.removeBlobs(d.Blobs)
		}
	}
	return result, err
}

type Stats struct {
	Threads     int64 `json:"threads"`
	Messages    int64 `json:"messages"`
	Deleted     int64 `json:"deleted"`
	TextBytes   int64 `json:"textBytes"`
	Attachments int64 `json:"attachments"`
	BlobBytes   int64 `json:"blobBytes"`
	StoreBytes  int64 `json:"storeBytes"`
}

func (c *Channel) Stats(ctx context.Context) (Stats, error) {
	s := Stats{StoreBytes: c.limits.Attach.Store}
	err := c.store.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM threads WHERE owner_of IS NOT NULL),count(*),
		COALESCE(sum(deleted_at IS NOT NULL),0),COALESCE(sum(CASE WHEN body IS NOT NULL THEN body_bytes ELSE 0 END),0),
		(SELECT count(*) FROM blobs WHERE attached=1 AND state='ready'),
		(SELECT COALESCE(sum(bytes),0) FROM blobs WHERE attached=1 AND state='ready') FROM messages WHERE version>0`).
		Scan(&s.Threads, &s.Messages, &s.Deleted, &s.TextBytes, &s.Attachments, &s.BlobBytes)
	return s, err
}

func (s *Service) AgentChat(ctx context.Context, a hub.Agent) (hub.ChatView, int, *hub.ChatQuestion, []string, string, error) {
	if a.Kind == "agy" {
		return hub.ChatView{State: "unavailable", Reason: "agy_chat", IdleWake: false}, 0, nil, nil, "", nil
	}
	view := hub.ChatView{State: "off"}
	c := s.channel
	p := Principal(ref(a))
	if why := agentUnavailable(a); why != "" {
		view.State, view.Reason = "unavailable", why
	} else {
		var process ownerProcess
		var sessionID string
		err := c.store.DB.QueryRowContext(ctx, `SELECT boot_id,pid,start,session FROM channel_sessions WHERE principal=?`, p).
			Scan(&process.boot, &process.pid, &process.start, &sessionID)
		if errors.Is(err, sql.ErrNoRows) {
			view.State, view.Reason = "unavailable", "no_hooks"
		} else if err != nil {
			return view, 0, nil, nil, "", err
		} else {
			view.IdleWake = a.Kind == "claude" && sessionID != "" && (a.Conv == nil || a.Conv.Key == "claude/"+sessionID) &&
				s.idleWake(p, process, sessionID)
			since, err := switchOn(ctx, c.store.DB, ref(a), process)
			if err != nil {
				return view, 0, nil, nil, "", err
			}
			if since != 0 {
				view.State, view.Since = "on", since
			}
		}
	}
	var unread int
	var first sql.NullString
	err := c.store.DB.QueryRowContext(ctx, `SELECT count(*),(SELECT n.body FROM messages n JOIN deliveries d ON d.msg=n.id
		JOIN threads t ON t.id=n.thread WHERE t.owner_of=? AND n.deleted_at IS NULL AND d.recipient='owner' AND d.state='queued'
		ORDER BY n.created_at DESC,n.rowid DESC LIMIT 1)
		FROM messages m JOIN deliveries d ON d.msg=m.id JOIN threads t ON t.id=m.thread
		WHERE t.owner_of=? AND d.recipient='owner' AND d.state='queued' AND m.deleted_at IS NULL`, p, p).Scan(&unread, &first)
	if err != nil {
		return view, 0, nil, nil, "", err
	}
	question := &hub.ChatQuestion{}
	err = c.store.DB.QueryRowContext(ctx, `SELECT id,body,created_at FROM messages WHERE sender=? AND version>0
		AND json_extract(question,'$.state')='open' AND expires_at>? ORDER BY created_at DESC,rowid DESC LIMIT 1`, p, c.now().UnixMilli()).
		Scan(&question.Msg, &question.Text, &question.At)
	if errors.Is(err, sql.ErrNoRows) {
		question = nil
	} else if err != nil {
		return view, 0, nil, nil, "", err
	}
	if question != nil {
		question.Text = agentwire.Clip(agentwire.AskDisplay(question.Text), 200)
	}
	now := c.now()
	rows, err := c.store.DB.QueryContext(ctx, `SELECT m.id,count(*) FILTER (WHERE d.state IN ('queued','claimed')) OVER ()
		FROM messages m JOIN deliveries d ON d.msg=m.id JOIN threads t ON t.id=m.thread
		WHERE t.owner_of=? AND m.sender='owner' AND m.deleted_at IS NULL
		AND ((d.state IN ('queued','claimed') AND d.expires_at>?) OR (d.state='read' AND d.read_at>?))
		ORDER BY m.created_at,m.rowid LIMIT 64`, p, now.UnixMilli(), now.Add(-10*time.Minute).UnixMilli())
	if err != nil {
		return view, 0, nil, nil, "", err
	}
	defer rows.Close()
	var pending []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id, &view.Unread); err != nil {
			return view, 0, nil, nil, "", err
		}
		pending = append(pending, id)
	}
	line, _, _ := strings.Cut(first.String, "\n")
	return view, unread, question, pending, agentwire.Clip(agentwire.AskDisplay(line), 160), rows.Err()
}

func (c *Channel) Slots(ctx context.Context, m, term, key string, start, end int64, ids []string, times *[2]int64) ([]Message, error) {
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	query := ` AND t.owner_of=COALESCE(NULLIF(?,''),
		(SELECT 'agent:'||machine||'/'||terminal FROM sightings WHERE machine=? AND conv_key=?))
		AND (m.id IN (SELECT value FROM json_each(?)) OR
			(m.slot_key=? AND CAST(substr(m.slot_event,1,instr(m.slot_event,':')-1) AS INTEGER)>=?
			AND CAST(substr(m.slot_event,1,instr(m.slot_event,':')-1) AS INTEGER)<?)`
	args := []any{term, m, key, string(list), key, start, end}
	if times != nil {
		query += ` OR (m.sender<>'owner' AND m.sender_conv=? AND m.auto_reply=0 AND COALESCE(m.slot_key,'')=''
			AND (?=0 OR m.created_at>=?) AND (?=0 OR m.created_at<?))`
		args = append(args, key, times[0], times[0], times[1], times[1])
	}
	return c.list(ctx, query+`) ORDER BY m.created_at,m.rowid`, args...)
}

// HasEarlierChat also returns true when a relevant row has no reliable slot.
// sender_conv and read_conv identify a conversation, not a byte position.
func (c *Channel) HasEarlierChat(ctx context.Context, m, principal, key string, start int64) (bool, error) {
	if principal == "" {
		err := c.store.DB.QueryRowContext(ctx, `SELECT 'agent:'||machine||'/'||terminal FROM sightings WHERE machine=? AND conv_key=?`, m, key).Scan(&principal)
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		if err != nil {
			return true, err
		}
	}
	rows, err := c.store.DB.QueryContext(ctx, `SELECT COALESCE(m.slot_key,''),COALESCE(m.slot_event,'')
		FROM threads t JOIN messages m ON m.thread=t.id LEFT JOIN deliveries d ON d.msg=m.id
		WHERE t.owner_of=? AND m.version>0 AND (m.slot_key=?
			OR (m.sender<>'owner' AND COALESCE(NULLIF(m.sender_conv,''),?)=?)
			OR (m.sender='owner' AND COALESCE(NULLIF(d.read_conv,''),?)=?))`, principal, key, key, key, key, key)
	if err != nil {
		return true, err
	}
	defer rows.Close()
	for rows.Next() {
		var slotKey, slotEvent string
		if err := rows.Scan(&slotKey, &slotEvent); err != nil {
			return true, err
		}
		pos, err := transcript.ParseID(slotEvent)
		if slotKey != key || err != nil || pos.Off < start {
			return true, nil
		}
	}
	err = rows.Err()
	return err != nil, err
}
