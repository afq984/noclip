// Package channel stores agent messages and owns their delivery policy.
package channel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/filelink"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/hub/uploads"
)

const (
	MaxBody     = agentwire.MaxBody
	InboxBudget = agentwire.InboxBudget
	lease       = 30 * time.Second
	day         = 24 * time.Hour
)

type Limits struct {
	BodyBytes, Unread, PerMinute, BodyDays, StopRingsPerTurn int
	Attach                                                   blob.Limits
}

func DefaultLimits() Limits {
	return Limits{BodyBytes: MaxBody, Unread: 64, PerMinute: 30, StopRingsPerTurn: 4, Attach: blob.DefaultLimits()}
}

func refuse(code string) error { return agentwire.Refuse(code) }

type Refusal = agentwire.Refusal
type Send = agentwire.Send
type Sent = agentwire.Sent
type Msg = agentwire.Msg
type More = agentwire.More
type Pull = agentwire.Pull
type Filter struct {
	Thread, From, Msg, ReplyTo string
	One                        bool
	Budget                     int
	Process                    *ownerProcess
}

type Channel struct {
	store   *store.Store
	limits  Limits
	now     func() time.Time
	started int64
	*uploads.Store
}

// New is the hub's channel. It sweeps at once; swept is told of the uploads that
// this and each later Sweep removes.
func New(ctx context.Context, db *store.Store, limits Limits, swept ...func(ids []string)) (*Channel, error) {
	if limits.StopRingsPerTurn <= 0 {
		limits.StopRingsPerTurn = DefaultLimits().StopRingsPerTurn
	}
	limits.Attach = limits.Attach.OrDefault()
	c := &Channel{store: db, limits: limits, now: time.Now, started: time.Now().UnixMilli()}
	var hook func([]string)
	if len(swept) > 0 {
		hook = swept[0]
	}
	files, err := uploads.New(ctx, db, limits.Attach, hook)
	if err != nil {
		return nil, err
	}
	c.Store = files
	if _, err := db.DB.ExecContext(ctx, `UPDATE deliveries
		SET state='queued', claim=NULL, lease_until=NULL, attempts=attempts+1 WHERE state='claimed'`); err != nil {
		return nil, err
	}
	return c, c.Sweep(ctx)
}

func agentPrefix(machine string) string { return "agent:" + machine + "/" }
func Principal(a hub.AgentRef) string   { return agentPrefix(a.M) + a.Term }
func ref(a hub.Agent) hub.AgentRef      { return hub.AgentRef{M: a.M, Term: a.Term} }

func principalPrefix(p string) string {
	// Machine IDs may contain slashes. Terminal IDs cannot.
	i := strings.LastIndexByte(p, '/')
	return p[:i+1]
}

func Label(a hub.Agent) string {
	for _, raw := range []string{a.AgentName, a.Label} {
		label := agentwire.CleanLabel(raw)
		lower := strings.ToLower(label)
		if label != "" && !strings.Contains(lower, "owner") && !strings.HasPrefix(lower, "agent ") &&
			lower != "you" && lower != "noclip" && lower != "hub" {
			return label
		}
	}
	return a.Kind + "-" + a.Term
}

func Labels(machine string, agents []hub.Agent) map[string]string {
	counts := make(map[string]int, len(agents))
	out := make(map[string]string, len(agents))
	for _, a := range agents {
		if a.M != machine {
			continue
		}
		label := Label(a)
		counts[label]++
		out[Principal(ref(a))] = label
	}
	for _, a := range agents {
		p := Principal(ref(a))
		if label, ok := out[p]; ok && counts[label] > 1 {
			out[p] = label + "-" + a.Term
		}
	}
	return out
}

func ownerLabel(sender hub.Agent, agents []hub.Agent) string {
	label := Label(sender)
	for _, a := range agents {
		if ref(a) != ref(sender) && Label(a) == label {
			return label + "-" + sender.Term
		}
	}
	return label
}

func resolve(sender hub.Agent, to string, agents []hub.Agent, labels map[string]string) (hub.Agent, error) {
	if to == "owner" {
		return hub.Agent{}, refuse("chat_off")
	}
	if to == "manager" {
		if sender.Managed == nil || sender.Managed.By == nil {
			return hub.Agent{}, refuse("no_manager")
		}
		to = Principal(*sender.Managed.By)
	}
	address := agentwire.Address(to)
	machinePrefix := principalPrefix(address)
	foreignAddress := machinePrefix != "" && machinePrefix != sender.M+"/"
	explicit := address != to && machinePrefix != ""
	if explicit && foreignAddress {
		return hub.Agent{}, refuse("other_machine")
	}
	var found hub.Agent
	if machinePrefix == sender.M+"/" {
		for _, a := range agents {
			if a.M == sender.M && address == a.M+"/"+a.Term {
				found = a
				break
			}
		}
	}
	if found.Term == "" && !explicit {
		for _, a := range agents {
			if a.M != sender.M || to != Label(a) && to != labels[Principal(ref(a))] {
				continue
			}
			if found.Term != "" {
				return hub.Agent{}, refuse("ambiguous_recipient")
			}
			found = a
		}
	}
	switch {
	case found.Term == "" && foreignAddress:
		return hub.Agent{}, refuse("other_machine")
	case found.Term == "":
		return hub.Agent{}, refuse("unknown_recipient")
	case ref(found) == ref(sender):
		return hub.Agent{}, refuse("self")
	case found.Kind == "agy":
		if err := agentwire.AgyModeRefusal(found.AgyMode); err != nil {
			return hub.Agent{}, err
		}
		return found, nil
	case found.CodexMode == "daemon":
		return hub.Agent{}, refuse("codex_daemon")
	case found.Kind == "codex" && found.CodexMode != "embedded":
		return hub.Agent{}, refuse("codex_mode_unknown")
	default:
		return found, nil
	}
}

func conv(a hub.Agent) any {
	if a.Conv != nil {
		return a.Conv.Key
	}
	return nil
}

func linked(a, b hub.Agent) bool {
	return a.M == b.M && a.Managed != nil && a.Managed.By != nil && *a.Managed.By == ref(b)
}

func (c *Channel) Send(ctx context.Context, sender hub.Agent, agents []hub.Agent, req Send) (Sent, error) {
	return c.send(ctx, sender, agents, req, nil, nil)
}

func (c *Channel) send(ctx context.Context, sender hub.Agent, agents []hub.Agent, req Send, key *[32]byte, slot *agentwire.LastText, processes ...ownerProcess) (Sent, error) {
	var process ownerProcess
	if len(processes) > 0 {
		process = processes[0]
	}
	return c.sendWithLinks(ctx, sender, agents, req, key, slot, nil, process)
}

func (c *Channel) sendWithLinks(ctx context.Context, sender hub.Agent, agents []hub.Agent, req Send, key *[32]byte, slot *agentwire.LastText, links []filelink.Record, process ownerProcess) (Sent, error) {
	var sent Sent
	if len(req.CID) < 16 || len(req.CID) > 64 || (req.Thread != "" && req.ReplyTo != "") {
		return sent, refuse("bad_request")
	}
	now := c.now().UnixMilli()
	p := Principal(ref(sender))
	labels := Labels(sender.M, agents)
	cid := req.CID
	req.CID = ""
	raw, err := json.Marshal(req)
	if err != nil {
		return sent, err
	}
	sha := sha256.Sum256(raw)
	if key != nil {
		sha = *key
	}
	err = c.store.Tx(ctx, func(db *sql.Conn) error {
		old, previousRecipient, err := previousSend(ctx, db, p, cid, &sent)
		if err == nil {
			if !bytes.Equal(old, sha[:]) {
				return refuse("cid_conflict")
			}
			sent.Dup = true
			if previousRecipient == Owner {
				return ownerReplay(ctx, db, sender, process, &sent)
			}
			if principalPrefix(previousRecipient) != agentPrefix(sender.M) {
				return refuse("other_machine")
			}
			if req.AwaitsReply {
				sent.To = agentwire.Address(previousRecipient)
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var count int
		if err = db.QueryRowContext(ctx, `SELECT count(*) FROM messages WHERE sender=? AND created_at>?`, p, now-time.Minute.Milliseconds()).Scan(&count); err != nil {
			return err
		}
		if count >= c.limits.PerMinute {
			return refuse("rate_limited")
		}

		to, thread, err := sendTarget(ctx, db, sender, agents, req.To, req.Thread, req.ReplyTo)
		if err != nil {
			return err
		}
		req.Thread = thread
		if to == Owner {
			return c.sendToOwner(ctx, db, sender, process, ownerLabel(sender, agents), cid, sha, req, slot, links, now, &sent)
		}
		if len(req.Attachments) > 0 || req.Question != nil {
			return refuse("bad_request")
		}
		recipient, err := resolve(sender, to, agents, labels)
		if err != nil {
			return err
		}
		r := Principal(ref(recipient))
		if req.Thread != "" {
			// V1 threads have exactly two members. The first remaining message
			// records both, even when the original message has aged out.
			var a, b string
			err = db.QueryRowContext(ctx, `SELECT sender,recipient FROM messages JOIN deliveries ON msg=id
				WHERE thread=? ORDER BY seq LIMIT 1`, req.Thread).Scan(&a, &b)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				return refuse("not_found")
			case err != nil:
				return err
			case !(a == p && b == r || a == r && b == p):
				return refuse("not_linked")
			}
		} else if !linked(sender, recipient) && !linked(recipient, sender) {
			return refuse("not_linked")
		}

		if count, err = unreadCount(ctx, db, r, now); err != nil {
			return err
		}
		if count >= c.limits.Unread {
			return refuse("queue_full")
		}
		if len(req.Body) > c.limits.BodyBytes {
			return refuse("too_large")
		}
		req.Body, err = agentwire.Normalize(req.Body)
		if err != nil {
			return err
		}
		if req.AwaitsReply {
			sent.To = agentwire.Address(r)
		}
		return c.insert(ctx, db, sender, labels[p], r, cid, sha, req, false, now, &sent)
	})
	return sent, err
}

func sendTarget(ctx context.Context, db queryRower, sender hub.Agent, agents []hub.Agent, requested, thread, replyTo string) (string, string, error) {
	to := requested
	p := Principal(ref(sender))
	if replyTo != "" {
		var original string
		err := db.QueryRowContext(ctx, `SELECT m.thread,m.sender,d.recipient FROM messages m JOIN deliveries d ON m.id=d.msg WHERE m.id=?`, replyTo).
			Scan(&thread, &to, &original)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return "", "", refuse("not_found")
		case err != nil:
			return "", "", err
		case original != p:
			return "", "", refuse("not_member")
		case to != Owner && principalPrefix(to) != agentPrefix(sender.M):
			return "", "", refuse("other_machine")
		}
		if requested != "" && !(requested == Owner && to == Owner) {
			target, e := resolve(sender, requested, agents, Labels(sender.M, agents))
			if e != nil {
				return "", "", e
			}
			if Principal(ref(target)) != to {
				return "", "", refuse("not_member")
			}
		}
	}
	if thread != "" && to != Owner {
		var ownerOf sql.NullString
		if err := db.QueryRowContext(ctx, `SELECT owner_of FROM threads WHERE id=?`, thread).Scan(&ownerOf); err == nil && ownerOf.Valid {
			if ownerOf.String != p {
				return "", "", refuse("not_member")
			}
			if to != "" {
				return "", "", refuse("not_member")
			}
			to = Owner
		}
	}
	return to, thread, nil
}

func (c *Channel) insert(ctx context.Context, db *sql.Conn, sender hub.Agent, label, recipient, cid string, sha [32]byte, req Send, auto bool, now int64, sent *Sent) error {
	return c.insertAs(ctx, db, Principal(ref(sender)), conv(sender), label, recipient, cid, sha, req, auto, now, sent)
}

func (c *Channel) insertAs(ctx context.Context, db *sql.Conn, p string, senderConv any, label, recipient, cid string, sha [32]byte, req Send, auto bool, now int64, sent *Sent) error {
	if p != Owner && recipient != Owner {
		prefix := principalPrefix(p)
		if prefix == "" || principalPrefix(recipient) != prefix {
			return refuse("other_machine")
		}
	}
	sent.Msg, sent.Thread = hub.ID("msg_", 10), req.Thread
	if sent.Thread == "" {
		sent.Thread = hub.ID("thr_", 10)
		if _, err := db.ExecContext(ctx, `INSERT INTO threads(id,created_by,created_at) VALUES(?,?,?)`, sent.Thread, p, now); err != nil {
			return err
		}
	}
	if err := db.QueryRowContext(ctx, `UPDATE threads SET last_seq=last_seq+1 WHERE id=? RETURNING last_seq`, sent.Thread).Scan(&sent.Seq); err != nil {
		return err
	}
	bodySHA := sha256.Sum256([]byte(req.Body))
	_, err := db.ExecContext(ctx, `INSERT INTO messages(id,thread,seq,sender,sender_conv,sender_label,cid,req_sha,reply_to,
		awaits_reply,auto_reply,body,body_sha,body_bytes,created_at,expires_at,chat_conv)
		VALUES(?,?,?,?,CASE WHEN ?<>'owner' THEN ? END,?,NULLIF(?,''),?,NULLIF(?,''),?,?,?,?,?,?,?,
		(SELECT COALESCE(NULLIF(?,''),observed.conv_key)
		 FROM threads t LEFT JOIN chat_observed_conversations observed ON observed.principal=t.owner_of
		   AND (observed.boot_id,observed.pid,observed.start)=(t.owner_boot,t.owner_pid,t.owner_start)
		 WHERE t.id=? AND t.owner_of IS NOT NULL))`,
		sent.Msg, sent.Thread, sent.Seq, p, p, senderConv, label, cid, sha[:], req.ReplyTo,
		req.AwaitsReply, auto, req.Body, bodySHA[:], len(req.Body), now, now+day.Milliseconds(), senderConv, sent.Thread)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO deliveries(msg,recipient,state,expires_at) VALUES(?,?,'queued',?)`, sent.Msg, recipient, now+day.Milliseconds())
	return err
}
