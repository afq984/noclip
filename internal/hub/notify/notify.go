// Package notify decides persistent notification episodes; text remains in memory.
package notify

import (
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/secrets"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/hub/webpush"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type Presence struct {
	M       string    `json:"m"`
	Term    string    `json:"term"`
	View    string    `json:"view"`
	Visible bool      `json:"visible"`
	Active  bool      `json:"active"`
	At      time.Time `json:"-"`
}
type Rules struct {
	NeedsYou    bool   `json:"needsYou"`
	Finished    bool   `json:"finished"`
	Chat        bool   `json:"chat"`
	Errors      bool   `json:"errors"`
	Unreachable bool   `json:"unreachable"`
	ShowText    bool   `json:"showText"`
	SnoozeUntil *int64 `json:"snoozeUntil"`
}
type burst struct {
	start       time.Time
	count       int
	names, tags []string
	news        bool // one of them is not a question
}
type Manager struct {
	keysMu                                              sync.RWMutex
	Store                                               *store.Store
	State                                               *state.Registry
	Sender                                              *webpush.Sender
	NeedsDelay, FinishedDelay, ReminderDelay, DownDelay time.Duration
	// Turns reads how a box agent's turns went.
	Turns func(ctx context.Context, box, job string, n int64) (boxes.Turns, error)
	// Cuts reads the runs of boxes that stopped by themselves.
	Cuts     func(ctx context.Context, from, to int64) ([]boxes.Cut, error)
	mu       sync.Mutex
	presence map[string]Presence
	looked   map[string]int64 // when each box agent was last looked at, by this hub
	bursts   map[string]*burst
	tickMu   sync.Mutex
	failing  map[string]string // by agent, under tickMu
}

func New(s *store.Store, st *state.Registry, sender *webpush.Sender) *Manager {
	turns := func(ctx context.Context, box, job string, n int64) (boxes.Turns, error) {
		return boxes.ReadTurns(ctx, s, box, job, n)
	}
	cuts := func(ctx context.Context, from, to int64) ([]boxes.Cut, error) {
		return boxes.ReadCuts(ctx, s, from, to)
	}
	return &Manager{Store: s, State: st, Sender: sender, Turns: turns, Cuts: cuts, NeedsDelay: 20 * time.Second, FinishedDelay: 20 * time.Second, ReminderDelay: 15 * time.Minute, DownDelay: 5 * time.Minute, presence: map[string]Presence{}, bursts: map[string]*burst{}, failing: map[string]string{}, looked: map[string]int64{}}
}
func (n *Manager) Presence(id string, p Presence) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p.At = time.Now()
	n.presence[id] = p
}
func (n *Manager) Ping(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if p, ok := n.presence[id]; ok {
		p.At = time.Now()
		n.presence[id] = p
	}
}
func (n *Manager) Drop(id string) { n.mu.Lock(); delete(n.presence, id); n.mu.Unlock() }
func (n *Manager) visible(a hub.Agent, now time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, p := range n.presence {
		if p.M == a.M && p.Term == a.Term && p.Visible && p.Active && now.Sub(p.At) < 25*time.Second {
			return true
		}
	}
	return false
}
func (n *Manager) Rules(ctx context.Context, device string) (Rules, error) {
	var r Rules
	e := n.Store.DB.QueryRowContext(ctx, "SELECT needs_you,finished,errors,unreachable,show_text,snooze_until,chat FROM notify_rules WHERE device_id=?", device).Scan(&r.NeedsYou, &r.Finished, &r.Errors, &r.Unreachable, &r.ShowText, &r.SnoozeUntil, &r.Chat)
	return r, e
}
func (n *Manager) SetRules(ctx context.Context, device string, patch map[string]json.RawMessage) (Rules, error) {
	r, e := n.Rules(ctx, device)
	if e != nil {
		return r, e
	}
	for k, v := range patch {
		var dst any
		switch k {
		case "needsYou":
			dst = &r.NeedsYou
		case "finished":
			dst = &r.Finished
		case "chat":
			dst = &r.Chat
		case "errors":
			dst = &r.Errors
		case "unreachable":
			dst = &r.Unreachable
		case "showText":
			dst = &r.ShowText
		case "snoozeUntil":
			dst = &r.SnoozeUntil
		default:
			return r, errors.New("bad_request")
		}
		if string(v) == "null" && k != "snoozeUntil" {
			return r, errors.New("bad_request")
		}
		if e = json.Unmarshal(v, dst); e != nil {
			return r, errors.New("bad_request")
		}
	}
	_, e = n.Store.DB.ExecContext(ctx, "UPDATE notify_rules SET needs_you=?,finished=?,errors=?,unreachable=?,show_text=?,snooze_until=?,chat=?,updated_at=? WHERE device_id=?", r.NeedsYou, r.Finished, r.Errors, r.Unreachable, r.ShowText, r.SnoozeUntil, r.Chat, time.Now().UnixMilli(), device)
	return r, e
}
func (n *Manager) Subscribe(ctx context.Context, device, endpoint, pub, auth, replaces string) error {
	n.keysMu.RLock()
	defer n.keysMu.RUnlock()
	if len(endpoint) > 2048 {
		return errors.New("bad_request")
	}
	if _, e := webpush.Origin(endpoint); e != nil {
		return errors.New("bad_request")
	}
	p, e := base64.RawURLEncoding.DecodeString(pub)
	if e != nil {
		return errors.New("bad_request")
	}
	if _, e = ecdh.P256().NewPublicKey(p); e != nil {
		return errors.New("bad_request")
	}
	a, e := base64.RawURLEncoding.DecodeString(auth)
	if e != nil || len(a) != 16 {
		return errors.New("bad_request")
	}
	raw, _ := base64.RawURLEncoding.DecodeString(n.Sender.SnapshotKey().Pub)
	sha := sha256.Sum256(raw)
	return n.Store.Tx(ctx, func(c *sql.Conn) error {
		var owner string
		e := c.QueryRowContext(ctx, "SELECT device_id FROM push_subscriptions WHERE endpoint=?", endpoint).Scan(&owner)
		if e != nil && e != sql.ErrNoRows {
			return e
		}
		if owner != "" && owner != device {
			return errors.New("bad_request")
		}
		if _, e = c.ExecContext(ctx, `INSERT INTO push_subscriptions(endpoint,device_id,p256dh,auth,vapid_sha,created_at) VALUES(?,?,?,?,?,?) ON CONFLICT(endpoint) DO UPDATE SET p256dh=excluded.p256dh,auth=excluded.auth,vapid_sha=excluded.vapid_sha,fail_count=0`, endpoint, device, p, a, sha[:], time.Now().UnixMilli()); e != nil {
			return e
		}
		if replaces != "" && replaces != endpoint {
			_, e = c.ExecContext(ctx, "DELETE FROM push_subscriptions WHERE endpoint=? AND device_id=?", replaces, device)
		}
		return e
	})
}
func (n *Manager) Unsubscribe(ctx context.Context, device, endpoint string) error {
	_, e := n.Store.DB.ExecContext(ctx, "DELETE FROM push_subscriptions WHERE endpoint=? AND device_id=?", endpoint, device)
	return e
}
func (n *Manager) PruneKeys(ctx context.Context) error {
	raw, e := base64.RawURLEncoding.DecodeString(n.Sender.SnapshotKey().Pub)
	if e != nil {
		return e
	}
	h := sha256.Sum256(raw)
	_, e = n.Store.DB.ExecContext(ctx, "DELETE FROM push_subscriptions WHERE vapid_sha<>?", h[:])
	return e
}
func (n *Manager) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			n.Tick(ctx, now)
		}
	}
}

// closing gives the tags a push tells the phone to close. It reads only once a
// push is really sent.
type closing = func() ([]string, error)

// needsUser is the app's "Needs you" (agents.ts, needsYou).
func (n *Manager) needsUser(a hub.Agent) bool {
	if a.Quiet() {
		return false
	}
	if a.Status == "blocked" || a.ChatQuestion != nil {
		return true
	}
	// One that has to catch up, in a stopping or stopped box too
	// (catch-up.ts, mustCatchUp).
	if a.Elsewhere != nil && a.Elsewhere.State == "written" {
		return true
	}
	// A turn that the user's own Stop cut off doesn't wait for them
	// (driver-word.ts, lostOutcome), unless noclip has lost track of a later run.
	if a.Outcome != "unknown" || a.Driver != nil && a.Driver.UserStopped && !lostTrack(*a.Driver) {
		return false
	}
	if a.Box != nil {
		if b, ok := n.State.ListedBox(a.Box.Box); ok && turnWaitsForBox(b) {
			return false
		}
	}
	return true
}

// lostTrack says that noclip follows a run no further, which may still go on
// (driver-word.ts, lostTrack).
func lostTrack(d hub.Driver) bool {
	switch d.State {
	case "starting", "initializing", "live":
		return d.Reason != ""
	}
	return false
}

// turnWaitsForBox says that the app shows the box as stopping, stopped or
// starting (box-status.ts, boxStatus): an unfinished turn there doesn't wait for
// the user, who can't Resume until the box runs.
func turnWaitsForBox(b hub.Box) bool {
	switch b.Reason {
	case "start_unconfirmed", "stop_unconfirmed":
		return b.Router != "restart"
	case "incompatible", "unit_active", "incomplete", "pending_install", "start_failed", "exited", "stalled", "recovery_failed", "closed":
		return false
	}
	return b.Router == "" && (b.Phase == "stopping" || b.Phase == "stopped" || b.Phase == "starting")
}

func (n *Manager) attentionBadge(agents []hub.Agent) (badge int) {
	for _, a := range agents {
		if n.needsUser(a) {
			badge++
		}
	}
	return badge
}

// resolved is the agents whose notifications a push tells the phone to close:
// those whose latest one asked for the user, who isn't needed now, the newest
// first. One that says an agent finished or failed stays until it is opened.
func (n *Manager) resolved(ctx context.Context, agents []hub.Agent) ([]string, error) {
	calm := map[[2]string]bool{}
	for _, a := range agents {
		calm[[2]string{a.M, a.Term}] = !n.needsUser(a)
	}
	// SQLite takes kind from the row that has max(decided_at).
	rows, err := n.Store.DB.QueryContext(ctx, `SELECT machine,terminal FROM (
		SELECT machine,terminal,kind,max(decided_at) AS at FROM notifications WHERE result='sent' AND terminal<>'' GROUP BY machine,terminal)
		WHERE kind IN ('needs_you','reminder','chat_question') ORDER BY at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() && len(out) < 20 {
		var m, term string
		if err := rows.Scan(&m, &term); err != nil {
			return nil, err
		}
		if calm[[2]string{m, term}] {
			out = append(out, "agent:"+m+":"+term)
		}
	}
	return out, rows.Err()
}

// report logs what went wrong with one agent, once while it stays the same.
func (n *Manager) report(a hub.Agent, err error) {
	name := a.M + "/" + a.Term
	if err == nil {
		delete(n.failing, name)
	} else if said := err.Error(); n.failing[name] != said {
		n.failing[name] = said
		fmt.Fprintf(os.Stderr, "noclip: notifications for %s: %s\n", name, said)
	}
}

// Drain waits out a tick that read the list before a box disappeared.
func (n *Manager) Drain() {
	n.tickMu.Lock()
	n.tickMu.Unlock()
}

func (n *Manager) Tick(ctx context.Context, now time.Time) error {
	n.tickMu.Lock()
	defer n.tickMu.Unlock()
	if err := n.State.CleanupManaged(ctx, now); err != nil {
		return err
	}
	agents := n.State.All()
	badge := n.attentionBadge(agents)
	resolved := sync.OnceValues(func() ([]string, error) { return n.resolved(ctx, agents) })
	if e := n.summaries(ctx, now, badge); e != nil {
		return e
	}
	// One agent's trouble doesn't silence the others.
	for _, a := range agents {
		var err error
		if a.Box != nil {
			err = n.boxAgent(ctx, now, a, agents, badge, resolved)
		} else {
			err = n.terminalAgent(ctx, now, a, badge, resolved)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n.report(a, err)
	}
	if err := n.boxesStopped(ctx, now, badge, resolved); err != nil {
		n.report(hub.Agent{M: "box"}, err)
	}
	for _, m := range n.State.Machines() {
		if m.State == "down" && now.Sub(time.UnixMilli(m.Since)) >= n.DownDelay {
			if e := n.decide(ctx, now, hub.Agent{M: m.M, Name: m.Label}, fmt.Sprintf("u%d", m.Since), "unreachable", badge, resolved); e != nil {
				return e
			}
		}
	}
	return n.summaries(ctx, now, badge)
}

func (n *Manager) terminalAgent(ctx context.Context, now time.Time, a hub.Agent, badge int, resolved closing) error {
	if a.Stale {
		return nil
	}
	chat, err := n.chatPushes(ctx, a, now)
	if err != nil {
		return err
	}
	for _, message := range chat {
		if err := n.decide(ctx, now, a, "m"+message.id, message.kind, badge, resolved, message); err != nil {
			return err
		}
	}
	if a.Quiet() {
		return nil
	}
	if a.Status == "blocked" && now.Sub(time.UnixMilli(a.Since)) >= n.NeedsDelay {
		ep := fmt.Sprintf("b%d", a.StateSeq)
		if a.Ask != nil && a.Ask.HookOnly {
			ep = "a" + a.Ask.ID
		}
		if err := n.needsYou(ctx, now, a, ep, badge, resolved); err != nil {
			return err
		}
	}
	if (a.Status == "idle" || a.Status == "done") && a.TurnStartedAt > 0 && a.SettledAt-a.TurnStartedAt >= 60000 && now.Sub(time.UnixMilli(a.SettledAt)) >= n.FinishedDelay && !n.hasChatReply(ctx, a) {
		ep := fmt.Sprintf("c%d", a.CompletionSeq)
		if a.CompletionSeq == 0 {
			ep = fmt.Sprintf("s%d", a.StateSeq)
		}
		return n.decide(ctx, now, a, ep, "finished", badge, resolved)
	}
	return nil
}

// needsYou pushes a blocked period once, and reminds of it once.
func (n *Manager) needsYou(ctx context.Context, now time.Time, a hub.Agent, episode string, badge int, resolved closing) error {
	if err := n.decide(ctx, now, a, episode, "needs_you", badge, resolved); err != nil {
		return err
	}
	var at int64
	if e := n.Store.DB.QueryRowContext(ctx, "SELECT decided_at FROM notifications WHERE machine=? AND terminal=? AND episode=? AND kind='needs_you'", a.M, a.Term, episode).Scan(&at); e == nil && now.Sub(time.UnixMilli(at)) >= n.ReminderDelay {
		return n.decide(ctx, now, a, episode, "reminder", badge, resolved)
	}
	return nil
}
func (n *Manager) decide(ctx context.Context, now time.Time, a hub.Agent, episode, kind string, badge int, resolved closing, chat ...chatPush) error {
	visible := kind != "reminder" && n.visible(a, now)
	claimed := false
	e := n.Store.Tx(ctx, func(c *sql.Conn) error {
		r, e := c.ExecContext(ctx, "INSERT OR IGNORE INTO notifications(machine,terminal,episode,kind,conv_key,decided_at,result) VALUES(?,?,?,?,?,?,'pending')", a.M, a.Term, episode, kind, conv(a), now.UnixMilli())
		if e != nil {
			return e
		}
		count, _ := r.RowsAffected()
		claimed = count > 0
		if !claimed && !visible {
			r, e = c.ExecContext(ctx, "UPDATE notifications SET result='pending' WHERE machine=? AND terminal=? AND episode=? AND kind=? AND result='suppressed'", a.M, a.Term, episode, kind)
			if e != nil {
				return e
			}
			count, _ = r.RowsAffected()
			claimed = count > 0
		}
		if claimed && visible {
			_, e = c.ExecContext(ctx, "UPDATE notifications SET result='suppressed' WHERE machine=? AND terminal=? AND episode=? AND kind=?", a.M, a.Term, episode, kind)
			claimed = false
		}
		return e
	})
	if e != nil || !claimed {
		return e
	}
	rows, e := n.Store.DB.QueryContext(ctx, "SELECT id FROM devices WHERE revoked_at IS NULL")
	if e != nil {
		return e
	}
	var devices []string
	for rows.Next() {
		var d string
		rows.Scan(&d)
		devices = append(devices, d)
	}
	rows.Close()
	result := "disabled"
	pushed := 0
	type delivery struct {
		sub     webpush.Subscription
		payload map[string]any
	}
	var deliveries []delivery
	// Commit snooze counters and the at-most-once decision before network I/O.
	for _, device := range devices {
		rules, e := n.Rules(ctx, device)
		if e != nil {
			return e
		}
		enabled := rules.NeedsYou
		if kind == "finished" {
			enabled = rules.Finished
		}
		if kind == "error" || kind == "stopped" {
			enabled = rules.Errors
		}
		if kind == "unreachable" {
			enabled = rules.Unreachable
		}
		if kind == "chat" {
			enabled = rules.Chat
		}
		if !enabled {
			continue
		}
		if rules.SnoozeUntil != nil && *rules.SnoozeUntil > now.UnixMilli() {
			if e = n.snooze(ctx, device, a.Name); e != nil {
				return e
			}
			result = "snoozed"
			continue
		}
		if len(chat) == 0 && kind != "stopped" { // which counts for many agents
			b := n.bursts[device]
			if b == nil || now.Sub(b.start) >= 10*time.Second {
				b = &burst{start: now}
				n.bursts[device] = b
			}
			b.count++
			b.news = b.news || kind != "needs_you" && kind != "reminder"
			b.names = append(b.names, a.Name)
			b.tags = append(b.tags, "agent:"+a.M+":"+a.Term)
			if b.count >= 3 {
				result = "sent"
				continue
			}
		}
		subs, e := n.subscriptions(ctx, device)
		if e != nil {
			return e
		}
		if len(subs) == 0 {
			continue
		}
		closed, e := resolved()
		if e != nil {
			return e
		}
		payload := n.payload(a, kind, rules.ShowText, badge, closed, now)
		if len(chat) > 0 {
			chat[0].apply(payload, a, rules.ShowText)
		}
		for _, sub := range subs {
			deliveries = append(deliveries, delivery{sub, payload})
		}
		if len(subs) > 0 {
			result = "failed"
		}
	}
	if _, e = n.Store.DB.ExecContext(ctx, "UPDATE notifications SET result=? WHERE machine=? AND terminal=? AND episode=? AND kind=?", result, a.M, a.Term, episode, kind); e != nil {
		return e
	}
	success := map[string]bool{}
	var failures []string
	for _, d := range deliveries {
		copyPayload := map[string]any{}
		for k, v := range d.payload {
			copyPayload[k] = v
		}
		topic := webpush.Topic(a.M, a.Term)
		if strings.HasPrefix(episode, "adlg_") {
			topic = webpush.Topic(a.M, a.Term+":"+episode)
		}
		r := n.Sender.Send(ctx, d.sub, copyPayload, topic, kind == "finished")
		origin, _ := webpush.Origin(d.sub.Endpoint)
		if r.Status == 201 && r.Err == nil {
			pushed++
			success[origin] = true
		}
		if e = n.record(ctx, d.sub.Endpoint, r); e != nil {
			return e
		}
		if r.Status != 201 {
			failures = append(failures, d.sub.Endpoint)
		}
	}
	for _, endpoint := range failures {
		origin, _ := webpush.Origin(endpoint)
		if success[origin] {
			n.Store.DB.ExecContext(ctx, "DELETE FROM push_subscriptions WHERE endpoint=? AND fail_count>=5", endpoint)
		}
	}
	if pushed > 0 {
		result = "sent"
	}
	_, e = n.Store.DB.ExecContext(ctx, "UPDATE notifications SET result=?,pushed=? WHERE machine=? AND terminal=? AND episode=? AND kind=?", result, pushed, a.M, a.Term, episode, kind)
	return e
}
func conv(a hub.Agent) any {
	if a.Conv == nil {
		return nil
	}
	return a.Conv.Key
}
func (n *Manager) snooze(ctx context.Context, device, name string) error {
	return n.Store.Tx(ctx, func(c *sql.Conn) error {
		var raw sql.NullString
		var names []string
		if e := c.QueryRowContext(ctx, "SELECT snoozed_names FROM notify_rules WHERE device_id=?", device).Scan(&raw); e != nil {
			return e
		}
		json.Unmarshal([]byte(raw.String), &names)
		found := false
		for _, s := range names {
			if s == name {
				found = true
			}
		}
		if !found && len(names) < 5 {
			names = append(names, name)
		}
		b, _ := json.Marshal(names)
		_, e := c.ExecContext(ctx, "UPDATE notify_rules SET snoozed_n=snoozed_n+1,snoozed_names=? WHERE device_id=?", string(b), device)
		return e
	})
}
func (n *Manager) subscriptions(ctx context.Context, device string) ([]webpush.Subscription, error) {
	rows, e := n.Store.DB.QueryContext(ctx, "SELECT endpoint,device_id,p256dh,auth FROM push_subscriptions WHERE device_id=?", device)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []webpush.Subscription
	for rows.Next() {
		var s webpush.Subscription
		if e = rows.Scan(&s.Endpoint, &s.Device, &s.Public, &s.Auth); e != nil {
			return nil, e
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
func (n *Manager) record(ctx context.Context, endpoint string, r webpush.Result) error {
	if r.Status == 201 && r.Err == nil {
		_, e := n.Store.DB.ExecContext(ctx, "UPDATE push_subscriptions SET last_ok_at=?,fail_count=0 WHERE endpoint=?", time.Now().UnixMilli(), endpoint)
		return e
	}
	if r.Status == 404 || r.Status == 410 {
		_, e := n.Store.DB.ExecContext(ctx, "DELETE FROM push_subscriptions WHERE endpoint=?", endpoint)
		return e
	}
	_, e := n.Store.DB.ExecContext(ctx, "UPDATE push_subscriptions SET fail_count=fail_count+1 WHERE endpoint=?", endpoint)
	return e
}
func (n *Manager) payload(a hub.Agent, kind string, show bool, badge int, resolved []string, now time.Time) map[string]any {
	title := a.Name + " needs you"
	body := a.M + " · " + a.Kind
	if kind == "finished" {
		title = a.Name + " finished"
	}
	if kind == "unreachable" {
		title = a.Name + " is unreachable"
	}
	key := ""
	if a.Conv != nil {
		key = a.Conv.Key
	}
	u := "/a/" + url.PathEscape(a.M) + "/" + url.PathEscape(a.Term)
	q := url.Values{}
	if key != "" {
		q.Set("s", key)
	}
	if a.Ask != nil {
		q.Set("d", a.Ask.ID)
	}
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	out := map[string]any{"v": 1, "type": kind, "tag": "agent:" + a.M + ":" + a.Term, "title": title, "body": body, "url": u, "agent": map[string]string{"m": a.M, "term": a.Term, "key": key}, "badge": badge, "resolved": resolved, "ts": now.UnixMilli()}
	if show && a.Ask != nil {
		ask := webpush.CompactAsk(a.Ask)
		if ask != nil {
			out["ask"] = ask
		} else {
			out["askDropped"] = true
		}
		text := a.Ask.Subject
		if text == "" {
			text = a.Ask.Title
		}
		r := []rune(text + " · " + a.M)
		out["body"] = string(r[:min(120, len(r))])
		if a.Ask.Kind == "permission" {
			out["title"] = a.Name + " needs approval"
		}
	}
	if a.Box != nil {
		n.boxPayload(out, a, kind, show)
	}
	if kind == "stopped" { // about a box, not an agent: the tap opens the list
		out["type"], out["title"], out["body"], out["url"] = "error", a.Name+" stopped", a.Title, "/"
		delete(out, "agent")
	}
	return out
}
func (n *Manager) summaries(ctx context.Context, now time.Time, badge int) error {
	for device, b := range n.bursts {
		if now.Sub(b.start) >= 10*time.Second {
			if b.count >= 3 {
				if e := n.summary(ctx, device, b.count, b.news, b.names, b.tags, badge, now); e != nil {
					return e
				}
			}
			delete(n.bursts, device)
		}
	}
	rows, e := n.Store.DB.QueryContext(ctx, "SELECT device_id,snoozed_n,COALESCE(snoozed_names,'[]') FROM notify_rules WHERE snoozed_n>0 AND (snooze_until IS NULL OR snooze_until<=?)", now.UnixMilli())
	if e != nil {
		return e
	}
	type pending struct {
		d   string
		n   int
		raw string
	}
	var all []pending
	for rows.Next() {
		var p pending
		rows.Scan(&p.d, &p.n, &p.raw)
		all = append(all, p)
	}
	rows.Close()
	for _, p := range all {
		var names []string
		json.Unmarshal([]byte(p.raw), &names)
		if _, e = n.Store.DB.ExecContext(ctx, "UPDATE notify_rules SET snoozed_n=0,snoozed_names=NULL WHERE device_id=?", p.d); e != nil {
			return e
		}
		if e = n.summary(ctx, p.d, p.n, false, names, nil, badge, now); e != nil {
			return e
		}
	}
	return nil
}
func (n *Manager) summary(ctx context.Context, device string, count int, news bool, names, tags []string, badge int, now time.Time) error {
	rules, e := n.Rules(ctx, device)
	if e != nil {
		return e
	}
	if rules.SnoozeUntil != nil && *rules.SnoozeUntil > now.UnixMilli() {
		return nil
	}
	body := "Open noclip to review"
	if rules.ShowText {
		body = strings.Join(names, ", ")
		r := []rune(body)
		body = string(r[:min(120, len(r))])
	}
	title := fmt.Sprintf("%d agents need you", count)
	if news { // not only questions
		title = fmt.Sprintf("%d agents have news", count)
	}
	payload := map[string]any{"v": 1, "type": "summary", "tag": "summary", "title": title, "body": body, "url": "/", "badge": badge, "resolved": tags[:min(20, len(tags))], "ts": now.UnixMilli()}
	subs, e := n.subscriptions(ctx, device)
	if e != nil {
		return e
	}
	for _, sub := range subs {
		r := n.Sender.Send(ctx, sub, payload, "summary", false)
		if e = n.record(ctx, sub.Endpoint, r); e != nil {
			return e
		}
	}
	return nil
}
func (n *Manager) Test(ctx context.Context, device string) error {
	subs, e := n.subscriptions(ctx, device)
	if e != nil {
		return e
	}
	for _, sub := range subs {
		r := n.Sender.Send(ctx, sub, map[string]any{"v": 1, "type": "summary", "title": "noclip notifications work", "body": "This device is ready", "tag": "summary", "url": "/", "ts": time.Now().UnixMilli()}, "summary", false)
		if e = n.record(ctx, sub.Endpoint, r); e != nil {
			return e
		}
	}
	return nil
}

func (n *Manager) RotateVAPID(ctx context.Context, key secrets.VAPID) error {
	n.tickMu.Lock()
	defer n.tickMu.Unlock()
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	if _, e := n.Store.DB.ExecContext(ctx, "DELETE FROM push_subscriptions"); e != nil {
		return e
	}
	n.Sender.ReplaceKey(key)
	return nil
}
