package channel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/transcript"
)

const Owner = "owner"

type ownerProcess struct {
	boot  string
	pid   int
	start uint64
}

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func boundProcess(ctx context.Context, db queryRower, principal string) (p ownerProcess, err error) {
	err = db.QueryRowContext(ctx, `SELECT boot_id,pid,start FROM channel_sessions WHERE principal=?`, principal).Scan(&p.boot, &p.pid, &p.start)
	return
}

func switchOn(ctx context.Context, db queryRower, a hub.AgentRef, p ownerProcess) (int64, error) {
	var since int64
	err := db.QueryRowContext(ctx, `SELECT since FROM chat_switch WHERE machine=? AND terminal=? AND boot_id=? AND agent_pid=? AND agent_start=?`,
		a.M, a.Term, p.boot, p.pid, p.start).Scan(&since)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return since, err
}

func ownerThread(ctx context.Context, db *sql.Conn, principal string, p ownerProcess, now int64) (string, error) {
	id := hub.ID("thr_", 10)
	err := db.QueryRowContext(ctx, `INSERT INTO threads(id,created_by,created_at,owner_of,owner_boot,owner_pid,owner_start)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(owner_of,owner_boot,owner_pid,owner_start) WHERE owner_of IS NOT NULL
		DO UPDATE SET owner_of=excluded.owner_of RETURNING id`, id, principal, now, principal, p.boot, p.pid, p.start).Scan(&id)
	return id, err
}

type Unavailable struct{ Reason string }

func (e Unavailable) Error() string { return "chat_unavailable" }

func agentUnavailable(a hub.Agent) string {
	switch {
	case a.Term == "" || a.Kind == "":
		return "ended"
	case a.Kind == "agy":
		return "agy_chat"
	case a.CodexMode == "daemon":
		return "codex_daemon"
	case a.Kind == "codex" && a.CodexMode != "embedded":
		return "no_hooks"
	}
	return ""
}

func (s *Service) SetChat(ctx context.Context, a hub.Agent, device string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.channel
	now := c.now().UnixMilli()
	err := c.store.Tx(ctx, func(db *sql.Conn) error {
		if !on {
			if _, err := db.ExecContext(ctx, `DELETE FROM chat_switch WHERE machine=? AND terminal=?`, a.M, a.Term); err != nil {
				return err
			}
			return closeQuestions(ctx, db, Principal(ref(a)), "chat_off")
		}
		if why := agentUnavailable(a); why != "" {
			return Unavailable{why}
		}
		p, err := boundProcess(ctx, db, Principal(ref(a)))
		if errors.Is(err, sql.ErrNoRows) {
			return Unavailable{"no_hooks"}
		}
		if err != nil {
			return err
		}
		_, err = db.ExecContext(ctx, `INSERT INTO chat_switch VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(machine,terminal) DO UPDATE SET boot_id=excluded.boot_id,agent_pid=excluded.agent_pid,
			agent_start=excluded.agent_start,device_id=excluded.device_id,since=excluded.since
			WHERE chat_switch.boot_id!=excluded.boot_id OR chat_switch.agent_pid!=excluded.agent_pid OR chat_switch.agent_start!=excluded.agent_start`,
			a.M, a.Term, p.boot, p.pid, p.start, device, now)
		return err
	})
	if err == nil {
		s.changedLocked()
	}
	return err
}

func closeQuestions(ctx context.Context, db *sql.Conn, principal, reason string) error {
	_, err := db.ExecContext(ctx, `UPDATE messages SET question=json_set(question,'$.state','closed','$.closed',?)
		WHERE sender=? AND version>0 AND json_extract(question,'$.state')='open'`, reason, principal)
	return err
}

func (c *Channel) bind(ctx context.Context, a hub.AgentRef, p ownerProcess, id string) error {
	return c.store.Tx(ctx, func(db *sql.Conn) error {
		principal := Principal(a)
		if _, err := db.ExecContext(ctx, `INSERT INTO channel_sessions(principal,boot_id,pid,start,session)
			VALUES(?,?,?,?,?) ON CONFLICT(principal) DO UPDATE SET boot_id=excluded.boot_id,
			pid=excluded.pid,start=excluded.start,session=excluded.session`, principal, p.boot, p.pid, p.start, id); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM chat_switch WHERE machine=? AND terminal=?
			AND (boot_id!=? OR agent_pid!=? OR agent_start!=?)`, a.M, a.Term, p.boot, p.pid, p.start); err != nil {
			return err
		}
		const stale = `SELECT m.id FROM messages m JOIN threads t ON m.thread=t.id
			WHERE t.owner_of=? AND (t.owner_boot!=? OR t.owner_pid!=? OR t.owner_start!=?)`
		if _, err := db.ExecContext(ctx, `UPDATE messages SET question=json_set(question,'$.state','closed','$.closed','agent_restarted')
			WHERE id IN (`+stale+`) AND json_extract(question,'$.state')='open'`, principal, p.boot, p.pid, p.start); err != nil {
			return err
		}
		_, err := db.ExecContext(ctx, `UPDATE deliveries SET state='failed',reason='agent_restarted',claim=NULL,lease_until=NULL
			WHERE recipient=? AND state IN ('queued','claimed') AND msg IN (`+stale+`)`, principal, principal, p.boot, p.pid, p.start)
		return err
	})
}

func validOwnerSlot(agent hub.Agent, slot *agentwire.LastText) bool {
	if slot == nil || !strings.HasPrefix(slot.Key, agent.Kind+"/") || (agent.Conv != nil && agent.Conv.Key != slot.Key) {
		return false
	}
	_, keyErr := transcript.ParseKey(slot.Key)
	_, posErr := transcript.ParseID(slot.Event)
	return keyErr == nil && posErr == nil
}

func (c *Channel) sendToOwner(ctx context.Context, db *sql.Conn, agent hub.Agent, p ownerProcess, label, cid string, sha [32]byte, req Send, rawBytes *int, slot *agentwire.LastText, now int64, out *Sent) error {
	if agent.Kind == "agy" {
		return refuse("chat_off")
	}
	since, err := switchOn(ctx, db, ref(agent), p)
	if err != nil {
		return err
	}
	if since == 0 {
		return refuse("chat_off")
	}
	thread, err := ownerThread(ctx, db, Principal(ref(agent)), p, now)
	if err != nil {
		return err
	}
	if req.Thread != "" && req.Thread != thread {
		return refuse("not_member")
	}
	req.Thread = thread
	if req.Question == nil && req.AwaitsReply {
		req.Question = &agentwire.ChatQuestion{Question: req.Body, State: "open", AllowText: true}
		if err := c.normalizeWaitingChat(&req, rawBytes); err != nil {
			return err
		}
	} else if err := c.normalizeChat(&req, rawBytes); err != nil {
		return err
	}
	out.To, out.Owner = Owner, true
	if err := c.insert(ctx, db, agent, label, Owner, cid, sha, req, false, now, out); err != nil {
		return err
	}
	if validOwnerSlot(agent, slot) {
		if _, err := db.ExecContext(ctx, `UPDATE messages SET slot_key=?,slot_event=? WHERE id=?`, slot.Key, slot.Event, out.Msg); err != nil {
			return err
		}
	}
	if req.Question != nil {
		q, err := json.Marshal(req.Question)
		if err != nil {
			return err
		}
		if _, err = db.ExecContext(ctx, `UPDATE messages SET question=? WHERE id=?`, q, out.Msg); err != nil {
			return err
		}
	}
	if err := c.attach(ctx, db, out.Msg, Principal(ref(agent)), req.Attachments, now); err != nil {
		return err
	}
	out.Files, err = chatFiles(ctx, db, out.Msg)
	return err
}

func (c *Channel) normalizeWaitingChat(req *Send, rawBytes *int) error {
	question := req.Question
	req.Question = nil
	err := c.normalizeChat(req, rawBytes)
	req.Question = question
	question.Question = req.Body
	return err
}

func (c *Channel) normalizeChat(req *Send, rawBytes *int) error {
	n := len(req.Body)
	if rawBytes != nil {
		n = max(n, *rawBytes)
	}
	limit := c.limits.BodyBytes
	if req.Question != nil {
		limit = 2048
	}
	if n > limit {
		return refuse("too_large")
	}
	body, err := agentwire.Normalize(req.Body)
	if err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" && len(req.Attachments) == 0 {
		return refuse("bad_body")
	}
	req.Body = body
	if req.Question == nil {
		return nil
	}
	q := req.Question
	if len(req.Attachments) != 0 || strings.Contains(body, "\n") ||
		(len(q.Options) != 0 && (len(q.Options) < 2 || len(q.Options) > 4)) {
		return refuse("bad_body")
	}
	for _, option := range q.Options {
		if strings.TrimSpace(option.Label) == "" || !validOption(option.Label, 60) || !validOption(option.Hint, 200) {
			return refuse("bad_body")
		}
	}
	q.Question, q.State, q.Closed, q.AllowText, q.Answer = body, "open", "", true, nil
	return nil
}

func validOption(s string, n int) bool {
	normalized, err := agentwire.Normalize(s)
	return err == nil && !strings.ContainsAny(normalized, "\n\t") && utf8.RuneCountInString(s) <= n
}

func (c *Channel) attach(ctx context.Context, db *sql.Conn, msg, uploader string, ids []string, now int64) error {
	limits := c.limits.Attach
	if len(ids) > limits.PerMessage {
		return refuse("too_many_files")
	}
	var total int64
	for i, id := range ids {
		var size int64
		err := db.QueryRowContext(ctx, `UPDATE blobs SET attached=1 WHERE id=? AND uploader=? AND state='ready'
			AND attached=0 AND created_at>? RETURNING bytes`, id, uploader, now-time.Hour.Milliseconds()).Scan(&size)
		if errors.Is(err, sql.ErrNoRows) {
			return refuse("bad_attachment")
		}
		if err != nil {
			return err
		}
		total += size
		if total > limits.Message {
			return refuse("too_large")
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO message_blobs VALUES(?,?,?)`, msg, i+1, id); err != nil {
			return err
		}
	}
	return nil
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func chatFiles(ctx context.Context, db queryer, msg string) ([]agentwire.File, error) {
	rows, err := db.QueryContext(ctx, `SELECT b.id,b.name,b.media,b.bytes,b.sha256,
		COALESCE(b.width,0),COALESCE(b.height,0),COALESCE(b.frames,0)
		FROM message_blobs mb JOIN blobs b ON b.id=mb.blob WHERE mb.msg=? AND b.state='ready' ORDER BY mb.ord`, msg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var files []agentwire.File
	for rows.Next() {
		var f agentwire.File
		var sha []byte
		if err := rows.Scan(&f.Blob, &f.Name, &f.Media, &f.Bytes, &sha, &f.Width, &f.Height, &f.Frames); err != nil {
			return nil, err
		}
		f.SHA256 = hex.EncodeToString(sha)
		files = append(files, f)
	}
	return files, rows.Err()
}

func (s *Service) SendOwner(ctx context.Context, a hub.Agent, device string, req Send) (Message, error) {
	return s.ownerRequest(ctx, a, device, req, nil)
}

func (s *Service) AnswerOwner(ctx context.Context, device string, cid string, answer agentwire.ChatAnswer) (Message, error) {
	answer.By = agentwire.Answerer{Device: device}
	return s.ownerRequest(ctx, hub.Agent{}, device, Send{CID: cid, ReplyTo: answer.To}, &answer)
}

func (s *Service) ownerRequest(ctx context.Context, a hub.Agent, device string, req Send, answer *agentwire.ChatAnswer) (Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.channel
	now := c.now().UnixMilli()
	if len(req.CID) < 16 || len(req.CID) > 64 {
		return Message{}, refuse("bad_request")
	}
	raw, err := json.Marshal(struct {
		Request Send
		Target  hub.AgentRef
		Answer  *agentwire.ChatAnswer
	}{req, ref(a), answer})
	if err != nil {
		return Message{}, err
	}
	sha := sha256.Sum256(raw)
	var result Sent
	err = c.store.Tx(ctx, func(db *sql.Conn) error {
		var previous []byte
		err := db.QueryRowContext(ctx, `SELECT id,req_sha FROM messages WHERE sender='owner' AND cid=?`, req.CID).Scan(&result.Msg, &previous)
		if err == nil {
			if !bytes.Equal(previous, sha[:]) {
				return refuse("cid_conflict")
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if answer != nil {
			var principal string
			var question []byte
			err := db.QueryRowContext(ctx, `SELECT t.owner_of,m.thread,m.question FROM messages m JOIN threads t ON t.id=m.thread
				WHERE m.id=? AND m.sender!='owner' AND m.deleted_at IS NULL AND m.expires_at>? AND m.question IS NOT NULL AND t.owner_of IS NOT NULL`,
				req.ReplyTo, now).Scan(&principal, &req.Thread, &question)
			if errors.Is(err, sql.ErrNoRows) {
				return refuse("too_late")
			}
			if err != nil {
				return err
			}
			a = s.findAgent(principal)
			var q agentwire.ChatQuestion
			if err := json.Unmarshal(question, &q); err != nil {
				return err
			}
			if q.State != "open" {
				return refuse("too_late")
			}
			if err := fillAnswer(ctx, db, &q, answer, now); err != nil {
				return err
			}
			req.Body = answer.Text
			if len(answer.Labels) != 0 {
				req.Body = strings.Join(answer.Labels, ", ")
				if answer.Text != "" {
					req.Body += "\n" + answer.Text
				}
			}
			body, err := json.Marshal(q)
			if err != nil {
				return err
			}
			if _, err := db.ExecContext(ctx, `UPDATE messages SET question=? WHERE id=?`, body, req.ReplyTo); err != nil {
				return err
			}
		}
		switch agentUnavailable(a) {
		case "agy_chat":
			return Unavailable{"agy_chat"}
		case "codex_daemon":
			return refuse("codex_daemon")
		case "ended":
			return refuse("agent_gone")
		}
		p := Principal(ref(a))
		process, err := boundProcess(ctx, db, p)
		if errors.Is(err, sql.ErrNoRows) {
			return refuse("chat_off")
		}
		if err != nil {
			return err
		}
		since, err := switchOn(ctx, db, ref(a), process)
		if err != nil {
			return err
		}
		if since == 0 {
			return refuse("chat_off")
		}
		thread, err := ownerThread(ctx, db, p, process, now)
		if err != nil {
			return err
		}
		if req.ReplyTo != "" {
			var matched bool
			if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE id=? AND thread=? AND deleted_at IS NULL)`, req.ReplyTo, thread).Scan(&matched); err != nil {
				return err
			}
			if !matched {
				return refuse("not_found")
			}
		}
		req.Thread = thread
		if err := c.normalizeChat(&req, nil); err != nil {
			return err
		}
		var unread, recent int
		if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM deliveries WHERE recipient=? AND state IN ('queued','claimed') AND expires_at>?),
			(SELECT count(*) FROM messages WHERE sender='owner' AND created_at>?)`, p, now, now-time.Minute.Milliseconds()).Scan(&unread, &recent); err != nil {
			return err
		}
		if unread >= c.limits.Unread {
			return refuse("queue_full")
		}
		if recent >= c.limits.PerMinute {
			return refuse("rate_limited")
		}
		if err := c.insertAs(ctx, db, Owner, nil, Label(a), p, req.CID, sha, req, false, now, &result); err != nil {
			return err
		}
		if answer != nil {
			data, err := json.Marshal(answer)
			if err != nil {
				return err
			}
			if _, err = db.ExecContext(ctx, `UPDATE messages SET answer=? WHERE id=?`, data, result.Msg); err != nil {
				return err
			}
		}
		return c.attach(ctx, db, result.Msg, device, req.Attachments, now)
	})
	if err != nil {
		return Message{}, err
	}
	s.changedLocked()
	return c.Message(ctx, result.Msg)
}

func (s *Service) findAgent(principal string) hub.Agent {
	for _, a := range s.agents() {
		if Principal(ref(a)) == principal {
			return a
		}
	}
	return hub.Agent{}
}

func fillAnswer(ctx context.Context, db *sql.Conn, q *agentwire.ChatQuestion, a *agentwire.ChatAnswer, now int64) error {
	if len(a.Picks) > len(q.Options) || (!q.Multi && len(a.Picks) > 1) || len(a.Text) > 2048 {
		return refuse("bad_body")
	}
	if len(a.Picks) == 0 && strings.TrimSpace(a.Text) == "" {
		return refuse("bad_body")
	}
	seen := map[int]bool{}
	a.Labels = []string{}
	for _, i := range a.Picks {
		if i < 0 || i >= len(q.Options) || seen[i] {
			return refuse("bad_body")
		}
		seen[i] = true
		a.Labels = append(a.Labels, q.Options[i].Label)
	}
	if a.Picks == nil {
		a.Picks = []int{}
	}
	text, err := agentwire.Normalize(a.Text)
	if err != nil {
		return err
	}
	if err := db.QueryRowContext(ctx, `SELECT name FROM devices WHERE id=? AND revoked_at IS NULL`, a.By.Device).Scan(&a.By.Name); err != nil {
		return err
	}
	a.Text, a.At = text, now
	q.State, q.Answer = "answered", a
	return nil
}

func (s *Service) Chat() *Channel                { return s.channel }
func (c *Channel) AttachmentLimits() blob.Limits { return c.limits.Attach }

func (c *Channel) autoReplyOwner(ctx context.Context, a hub.Agent, p ownerProcess, label string, since int64, body string, slot *agentwire.LastText) (bool, error) {
	if strings.TrimSpace(agentwire.CleanAutoBody(body)) == "" {
		return false, nil
	}
	now := c.now().UnixMilli()
	var result Sent
	err := c.store.Tx(ctx, func(db *sql.Conn) error {
		on, err := switchOn(ctx, db, ref(a), p)
		if err != nil || on == 0 {
			return err
		}
		var req Send
		err = db.QueryRowContext(ctx, `SELECT m.id,m.thread FROM messages m JOIN threads t ON t.id=m.thread JOIN deliveries d ON d.msg=m.id
			WHERE d.recipient=? AND d.state='read' AND d.read_at>=? AND m.sender='owner' AND m.deleted_at IS NULL
			AND t.owner_boot=? AND t.owner_pid=? AND t.owner_start=?
			AND NOT EXISTS (SELECT 1 FROM messages r WHERE r.thread=m.thread AND r.sender=d.recipient AND r.created_at>=d.read_at)
			ORDER BY d.read_at DESC,m.seq DESC LIMIT 1`, Principal(ref(a)), max(since, c.started), p.boot, p.pid, p.start).Scan(&req.ReplyTo, &req.Thread)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		req.Body = autoBody(body, c.limits.BodyBytes)
		if err := c.insert(ctx, db, a, label, Owner, "", [32]byte{}, req, true, now, &result); err != nil {
			return err
		}
		if slot != nil && slot.Key != "" && slot.Event != "" {
			_, err = db.ExecContext(ctx, `UPDATE messages SET slot_key=?,slot_event=? WHERE id=?`, slot.Key, slot.Event, result.Msg)
		}
		return err
	})
	return result.Msg != "", err
}

func (s *Service) MarkSlots(ids []string) {
	if len(ids) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.slots == nil {
		s.slots = make(map[string]time.Time)
	}
	now := s.channel.now()
	for _, id := range ids {
		s.slots[id] = now
	}
}

func (s *Service) PendingSlots(ids []string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, at := range s.slots {
		if s.channel.now().Sub(at) > 10*time.Minute {
			delete(s.slots, id)
		}
	}
	var out []string
	for _, id := range ids {
		if _, ok := s.slots[id]; !ok {
			out = append(out, id)
		}
	}
	return out
}
