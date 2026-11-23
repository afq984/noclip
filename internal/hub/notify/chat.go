package notify

import (
	"context"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/hub"
)

type chatPush struct {
	id, kind, key, body, label string
	count, images, files       int
	reply                      bool
}

func (n *Manager) chatPushes(ctx context.Context, a hub.Agent, now time.Time) ([]chatPush, error) {
	if a.UnreadChat == 0 {
		return nil, nil
	}
	principal := "agent:" + a.M + "/" + a.Term
	after := now.Add(-10 * time.Minute).UnixMilli()
	rows, err := n.Store.DB.QueryContext(ctx, `SELECT m.id,COALESCE(m.slot_key,m.sender_conv,''),m.body,m.auto_reply,m.sender_label,
		CASE WHEN json_extract(m.question,'$.state')='open' THEN 'chat_question' ELSE 'chat' END,
		(SELECT count(*) FROM message_blobs mb JOIN blobs b ON b.id=mb.blob WHERE mb.msg=m.id AND b.kind='image'),
		(SELECT count(*) FROM message_blobs mb JOIN blobs b ON b.id=mb.blob WHERE mb.msg=m.id AND b.kind='text')
		FROM messages m JOIN deliveries d ON d.msg=m.id WHERE m.sender=? AND d.recipient='owner'
		AND d.state='queued' AND m.deleted_at IS NULL AND m.created_at>?
		AND (m.question IS NULL OR json_extract(m.question,'$.state')='open')
		ORDER BY m.created_at DESC,m.rowid DESC`, principal, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []chatPush{}
	var plain *chatPush
	for rows.Next() {
		var p chatPush
		if err := rows.Scan(&p.id, &p.key, &p.body, &p.reply, &p.label, &p.kind, &p.images, &p.files); err != nil {
			return nil, err
		}
		if p.kind == "chat_question" {
			if len(out) == 0 {
				out = append(out, p)
			}
			continue
		}
		if plain == nil {
			plain = &p
		}
		plain.count++
	}
	if plain != nil {
		out = append([]chatPush{*plain}, out...)
	}
	return out, rows.Err()
}

var markdownLink = regexp.MustCompile(`!?\[([^\]]+)\]\([^)]*\)`)

func (c chatPush) apply(payload map[string]any, a hub.Agent, show bool) {
	label := c.label
	if label == "" {
		label = a.Name
	}
	title := label + " sent you a message"
	switch {
	case c.kind == "chat_question":
		title = label + " has a question"
	case c.count > 1:
		title = label + " sent you " + strconv.Itoa(c.count) + " messages"
	case c.reply:
		title = label + " replied"
	}
	kind := a.Kind
	switch kind {
	case "claude":
		kind = "Claude Code"
	case "codex":
		kind = "Codex"
	}
	body := a.M + " · " + kind
	if show {
		first, _, _ := strings.Cut(c.body, "\n")
		first = markdownLink.ReplaceAllString(first, "$1")
		first = strings.TrimSpace(strings.NewReplacer("**", "", "__", "", "`", "", "~~", "", "# ", "", "> ", "").Replace(first))
		parts := []string{}
		if first != "" {
			parts = append(parts, first)
		}
		if c.images > 0 {
			parts = append(parts, fileCount(c.images, "image"))
		}
		if c.files > 0 {
			parts = append(parts, fileCount(c.files, "file"))
		}
		parts = append(parts, a.M)
		body = strings.Join(parts, " · ")
	}
	runes := []rune(body)
	payload["title"], payload["body"] = title, string(runes[:min(120, len(runes))])
	delete(payload, "ask")
	delete(payload, "askDropped")
	key := c.key
	if key == "" && a.Conv != nil {
		key = a.Conv.Key
	}
	q := url.Values{"msg": {c.id}}
	if key != "" {
		q.Set("s", key)
	}
	payload["url"] = "/a/" + url.PathEscape(a.M) + "/" + url.PathEscape(a.Term) + "?" + q.Encode()
	payload["agent"] = map[string]string{"m": a.M, "term": a.Term, "key": key}
}

func fileCount(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	return strconv.Itoa(n) + " " + word
}

func (n *Manager) hasChatReply(ctx context.Context, a hub.Agent) bool {
	if a.TurnStartedAt == 0 {
		return false
	}
	var yes bool
	err := n.Store.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages m JOIN deliveries d ON d.msg=m.id
		WHERE m.sender=? AND d.recipient='owner' AND m.auto_reply=1 AND m.created_at>=?
		AND m.created_at<=? AND m.deleted_at IS NULL)`, "agent:"+a.M+"/"+a.Term, a.TurnStartedAt, a.SettledAt+5000).Scan(&yes)
	return err == nil && yes
}
