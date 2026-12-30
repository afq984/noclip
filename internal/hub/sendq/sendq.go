// Package sendq implements durable, idempotent per-terminal input lanes.
package sendq

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/approvals"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/transcript"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type Request struct {
	ResendOf string         `json:"resendOf,omitempty"`
	RID      string         `json:"rid"`
	M        string         `json:"m"`
	Term     string         `json:"term"`
	Kind     string         `json:"kind"`
	Aim      map[string]any `json:"aim"`
	Payload  map[string]any `json:"payload"`
	ClientAt int64          `json:"clientAt"`
	HeldMS   int64          `json:"heldMs"`
}
type Send struct {
	Verification Verification    `json:"verification,omitempty"`
	T            string          `json:"t"`
	RID          string          `json:"rid"`
	M            string          `json:"m,omitempty"`
	Term         string          `json:"term,omitempty"`
	Kind         string          `json:"kind,omitempty"`
	Version      int64           `json:"version"`
	State        string          `json:"state"`
	Outcome      string          `json:"outcome,omitempty"`
	Reason       string          `json:"reason,omitempty"`
	Detail       json.RawMessage `json:"detail,omitempty"`
	PromptID     string          `json:"promptId,omitempty"`
	QueuePos     int             `json:"queuePos,omitempty"`
	At           int64           `json:"at"`
	ID           int64           `json:"-"`
	Device       string          `json:"-"`
	Aim          map[string]any  `json:"-"`
	Payload      map[string]any  `json:"-"`
	Text         string          `json:"-"`
	TextSHA      []byte          `json:"-"`
	Accepted     int64           `json:"-"`
	Completion   int64           `json:"-"`
}
type Error string

func (e Error) Error() string { return string(e) }

type lane struct {
	awaitCompletion int64
	mu              sync.Mutex
	m, t            string
	wake            chan struct{}
	await           time.Time
	idle            time.Time
}
type Limits struct {
	hub.SendLimits
	PerDevice, HubBytes int
}

func DefaultLimits() Limits { return Limits{hub.DefaultSendLimits(), 32, 4 << 20} }

type Queue struct {
	Approvals     *approvals.Service
	VerifyBackoff []time.Duration
	VerifyWait    func(context.Context, time.Duration) error
	verifying     map[int64]bool
	stop          chan struct{}
	closeOnce     sync.Once
	closed        bool
	OnFrame       func(string, string, hub.Frame) int64
	Limits        Limits
	Store         *store.Store
	State         *state.Registry
	Coords        hub.Coordinators
	Expiry        time.Duration
	Timeout       time.Duration
	mu            sync.Mutex
	lanes         map[string]*lane
	recovered     map[int64]bool
	ctx           context.Context
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	notify        chan struct{}
}

func New(s *store.Store, st *state.Registry, c hub.Coordinators) *Queue {
	ctx, cancel := context.WithCancel(context.Background())
	q := &Queue{VerifyBackoff: []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 4 * time.Second, 4 * time.Second}, VerifyWait: waitVerification, verifying: map[int64]bool{}, stop: make(chan struct{}), Limits: DefaultLimits(), Store: s, State: st, Coords: c, Expiry: 24 * time.Hour, Timeout: 30 * time.Second, lanes: map[string]*lane{}, recovered: map[int64]bool{}, ctx: ctx, cancel: cancel, notify: make(chan struct{}, 1)}
	st.LockLane = func(m, t string) func() { l := q.getLane(m, t); l.mu.Lock(); return l.mu.Unlock }
	return q
}
func (q *Queue) Changed() <-chan struct{} { return q.notify }
func (q *Queue) signal() {
	select {
	case q.notify <- struct{}{}:
	default:
	}
}
func (q *Queue) getLane(m, t string) *lane {
	q.mu.Lock()
	defer q.mu.Unlock()
	k := m + "\x00" + t
	l := q.lanes[k]
	if l == nil {
		l = &lane{m: m, t: t, wake: make(chan struct{}, 1)}
		q.lanes[k] = l
		if !q.closed {
			q.wg.Add(1)
			go q.run(l)
		}
	}
	return l
}
func (q *Queue) Close() {
	q.closeOnce.Do(func() {
		q.mu.Lock()
		q.closed = true
		close(q.stop)
		q.mu.Unlock()
		done := make(chan struct{})
		go func() { q.wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(12 * time.Second):
		}
		q.cancel()
	})
}
func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func validKeys(k string) bool {
	return strings.Contains("|Up|Down|Left|Right|Tab|shift+tab|Enter|Escape|Backspace|ctrl+c|1|2|3|4|5|6|7|8|9|", "|"+k+"|") && k != ""
}
func validate(r Request, maxText int) error {
	if r.ResendOf != "" && (len(r.ResendOf) < 8 || len(r.ResendOf) > 64 || r.ResendOf == r.RID) {
		return Error("bad_request")
	}
	if len(r.RID) < 8 || len(r.RID) > 64 || len(r.M) < 1 || len(r.M) > 200 || len(r.Term) < 1 || len(r.Term) > 200 || r.Aim == nil || r.Payload == nil || r.HeldMS < 0 {
		return Error("bad_request")
	}
	allowed := map[string]bool{"conv": true, "lastPrompt": true, "dialog": true, "hash": true, "exact": true, "stable": true}
	for k, v := range r.Aim {
		if k == "inputSha" && r.Kind == "ask" {
			if _, ok := v.(string); !ok {
				return Error("bad_request")
			}
			continue
		}
		if k == "confirmMoved" && r.Kind == "text" && v == true {
			continue
		}
		if !allowed[k] {
			return Error("bad_request")
		}
		if v != nil {
			s, ok := v.(string)
			if !ok || len(s) > 256 || strings.ContainsAny(s, "\n\r\x00") {
				return Error("bad_request")
			}
		}
	}
	text := str(r.Payload, "text")
	switch r.Kind {
	case "text", "raw":
		if len(text) > maxText {
			return Error("too_large")
		}
		if text == "" || !utf8.ValidString(text) {
			return Error("bad_request")
		}
		for _, c := range text {
			if c == 127 || (c < 32 && c != '\t' && (c != '\n' || r.Kind == "raw")) {
				return Error("bad_request")
			}
		}
		for k, v := range r.Payload {
			if k == "text" {
				if _, ok := v.(string); !ok {
					return Error("bad_request")
				}
			} else if k == "submit" && r.Kind == "raw" {
				if _, ok := v.(bool); !ok {
					return Error("bad_request")
				}
			} else {
				return Error("bad_request")
			}
		}
		if r.Kind == "text" && str(r.Aim, "conv") == "" {
			return Error("bad_request")
		}
		if r.Kind == "raw" && str(r.Aim, "stable") == "" {
			return Error("bad_request")
		}
	case "ask":
		if _, ok := r.Aim["inputSha"]; ok {
			if str(r.Aim, "dialog") == "" {
				return Error("bad_request")
			}
			return validateExact(r, maxText)
		}
		if str(r.Aim, "dialog") == "" || str(r.Aim, "hash") == "" || len(r.Payload) > 2 || len(str(r.Payload, "option")) < 1 || len(str(r.Payload, "option")) > 8 {
			return Error("bad_request")
		}

		for k := range r.Payload {
			if k != "option" && k != "text" {
				return Error("bad_request")
			}
		}
		if v, ok := r.Payload["text"]; ok {
			if _, ok := v.(string); !ok || text == "" || text != strings.TrimSpace(text) || strings.ContainsAny(text, "\r\n") || !utf8.ValidString(text) {
				return Error("bad_request")
			}
			if len(text) > maxText {
				return Error("too_large")
			}
			for _, c := range text {
				if c == 127 || c < 32 && c != '\n' && c != '\t' {
					return Error("bad_request")
				}
			}
		}
	case "keys":
		if str(r.Aim, "dialog") == "" && str(r.Aim, "stable") == "" {
			return Error("bad_request")
		}
		if str(r.Aim, "dialog") != "" && str(r.Aim, "exact") == "" {
			return Error("bad_request")
		}
		raw, _ := json.Marshal(r.Payload["keys"])
		var keys []string
		if json.Unmarshal(raw, &keys) != nil || len(keys) < 1 || len(keys) > 20 {
			return Error("bad_request")
		}
		for _, k := range keys {
			if !validKeys(k) {
				return Error("bad_request")
			}
		}
		n := float64(1)
		if v, ok := r.Payload["count"]; ok {
			switch c := v.(type) {
			case float64:
				n = c
			case int:
				n = float64(c)
			default:
				return Error("bad_request")
			}
		}
		if n < 1 || n > 20 || n != float64(int(n)) || (n > 1 && (len(keys) != 1 || !strings.Contains("|Up|Down|Left|Right|", "|"+keys[0]+"|"))) {
			return Error("bad_request")
		}
		for k := range r.Payload {
			if k != "keys" && k != "count" {
				return Error("bad_request")
			}
		}
	case "interrupt":
		if len(r.Payload) != 1 || (str(r.Payload, "key") != "Escape" && str(r.Payload, "key") != "ctrl+c") {
			return Error("bad_request")
		}
	default:
		return Error("bad_request")
	}
	return nil
}

const cols = `id,device_id,rid,machine,terminal,kind,version,state,COALESCE(outcome,''),COALESCE(reason,''),COALESCE(detail,''),COALESCE(prompt_id,''),COALESCE(text,''),text_sha,aim,COALESCE(keys,'{}'),accepted_at,COALESCE(queued_completion,0),COALESCE(finished_at,started_at,accepted_at)`

type scanner interface{ Scan(...any) error }

func scan(row scanner) (Send, error) {
	var s Send
	var aim, payload, detail string
	err := row.Scan(&s.ID, &s.Device, &s.RID, &s.M, &s.Term, &s.Kind, &s.Version, &s.State, &s.Outcome, &s.Reason, &detail, &s.PromptID, &s.Text, &s.TextSHA, &aim, &payload, &s.Accepted, &s.Completion, &s.At)
	s.T = "send.state"
	if detail != "" {
		s.Detail = json.RawMessage(detail)
	}
	if s.Kind == "text" && s.Outcome == "unknown" {
		s.Verification = verification(s.Detail)
	}
	json.Unmarshal([]byte(aim), &s.Aim)
	json.Unmarshal([]byte(payload), &s.Payload)
	return s, err
}
func (q *Queue) Query(ctx context.Context, device, rid string) (Send, error) {
	s, e := scan(q.Store.DB.QueryRowContext(ctx, "SELECT "+cols+" FROM sends WHERE device_id=? AND rid=?", device, rid))
	if errors.Is(e, sql.ErrNoRows) {
		return Send{T: "send.state", RID: rid, State: "none"}, nil
	}
	if e == nil && s.State == "queued" {
		e = q.Store.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM sends WHERE machine=? AND terminal=? AND state='queued' AND (accepted_at<? OR (accepted_at=? AND id<=?))", s.M, s.Term, s.Accepted, s.Accepted, s.ID).Scan(&s.QueuePos)
	}
	return s, e
}
func (q *Queue) Since(ctx context.Context, device string, since int64) ([]Send, bool, error) {
	rows, e := q.Store.DB.QueryContext(ctx, "SELECT "+cols+" FROM sends WHERE device_id=? AND version>? ORDER BY version LIMIT 501", device, since)
	if e != nil {
		return nil, false, e
	}
	out := []Send{}
	for rows.Next() {
		s, err := scan(rows)
		if err != nil {
			rows.Close()
			return nil, false, err
		}
		out = append(out, s)
	}
	e = rows.Err()
	rows.Close()
	more := len(out) > 500
	if more {
		out = out[:500]
	}
	for i := range out {
		if out[i].State == "queued" {
			if e2 := q.Store.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM sends WHERE machine=? AND terminal=? AND state='queued' AND (accepted_at<? OR (accepted_at=? AND id<=?))", out[i].M, out[i].Term, out[i].Accepted, out[i].Accepted, out[i].ID).Scan(&out[i].QueuePos); e2 != nil {
				return nil, false, e2
			}
		}
	}
	return out, more, e
}
func (q *Queue) Submit(ctx context.Context, device string, r Request) (Send, error) {
	q.mu.Lock()
	closed := q.closed
	q.mu.Unlock()
	if closed {
		return Send{}, Error("bad_request")
	}
	if e := validate(r, q.Limits.TextBytes); e != nil {
		return Send{}, e
	}
	l := q.getLane(r.M, r.Term)
	l.mu.Lock()
	defer l.mu.Unlock()
	canonicalRequest := map[string]any{"m": r.M, "term": r.Term, "kind": r.Kind, "aim": r.Aim, "payload": r.Payload}
	if r.ResendOf != "" {
		canonicalRequest["resendOf"] = r.ResendOf
	}
	canonical, _ := json.Marshal(canonicalRequest)
	hash := sha256.Sum256(canonical)
	text := str(r.Payload, "text")
	aim, _ := json.Marshal(r.Aim)
	payload := map[string]any{}
	for k, v := range r.Payload {
		if k != "text" {
			payload[k] = v
		}
	}
	if str(r.Aim, "inputSha") != "" {
		text, payload = exactParts(r.Payload)
	}
	th := sha256.Sum256([]byte(coordapi.Normalize(text)))
	if r.ResendOf != "" {
		payload["resendOf"] = r.ResendOf
	}
	keys, _ := json.Marshal(payload)
	err := q.Store.Tx(ctx, func(c *sql.Conn) error {
		var old []byte
		e := c.QueryRowContext(ctx, "SELECT req_sha FROM sends WHERE device_id=? AND rid=?", device, r.RID).Scan(&old)
		if e == nil {
			if string(old) != string(hash[:]) {
				return Error("rid_conflict")
			}
			return nil
		}
		if e != sql.ErrNoRows {
			return e
		}
		if e = verificationGate(ctx, c, device, r, th[:]); e != nil {
			return e
		}
		state, outcome, reason := "accepted", "", ""
		var agentN, deviceN, bytes int
		if e = c.QueryRowContext(ctx, "SELECT COUNT(*),COALESCE(SUM(text_bytes),0) FROM sends WHERE state<>'done'").Scan(&agentN, &bytes); e != nil {
			return e
		}
		if e = c.QueryRowContext(ctx, "SELECT COUNT(*) FROM sends WHERE state<>'done' AND machine=? AND terminal=?", r.M, r.Term).Scan(&agentN); e != nil {
			return e
		}
		if e = c.QueryRowContext(ctx, "SELECT COUNT(*) FROM sends WHERE state<>'done' AND device_id=?", device).Scan(&deviceN); e != nil {
			return e
		}
		if agentN >= q.Limits.PerAgent || deviceN >= q.Limits.PerDevice || bytes+len(text) > q.Limits.HubBytes {
			state, outcome, reason = "done", "refused", "queue_full"
		}
		if (r.Kind == "text" || r.Kind == "raw") && r.HeldMS > int64(30*time.Minute/time.Millisecond) || r.Kind == "ask" && r.HeldMS > int64(5*time.Minute/time.Millisecond) {
			state, outcome, reason = "done", "expired", "held_too_long"
		}
		if r.Kind == "keys" && r.HeldMS > 0 {
			state, outcome, reason = "done", "refused", "screen_changed"
		}
		v, e := store.Version(ctx, c)
		if e != nil {
			return e
		}
		now := time.Now().UnixMilli()
		var txt, finished any
		if state != "done" && (r.Kind == "text" || r.Kind == "raw" || r.Kind == "ask") {
			txt = text
		}
		if state == "done" {
			finished = now
		}
		_, e = c.ExecContext(ctx, `INSERT INTO sends(device_id,rid,req_sha,machine,terminal,conv_key,kind,aim,dialog_id,keys,text,text_sha,text_bytes,state,outcome,reason,held_ms,client_at,accepted_at,finished_at,version) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,NULLIF(?,''),NULLIF(?,''),?,?,?,?,?)`, device, r.RID, hash[:], r.M, r.Term, str(r.Aim, "conv"), r.Kind, string(aim), str(r.Aim, "dialog"), string(keys), txt, th[:], len(text), state, outcome, reason, r.HeldMS, r.ClientAt, now, finished, v)
		return e
	})
	if err != nil {
		return Send{}, err
	}
	q.signal()
	q.publishQueued(r.M, r.Term)
	select {
	case l.wake <- struct{}{}:
	default:
	}
	return q.Query(ctx, device, r.RID)
}
func (q *Queue) transition(ctx context.Context, s Send, to string, result coordapi.SendResult, completion int64) error {
	recoverObserve := false
	e := q.Store.Tx(ctx, func(c *sql.Conn) error {
		v, e := store.Version(ctx, c)
		if e != nil {
			return e
		}
		now := time.Now().UnixMilli()
		var out, reason, detail, finish, start any
		if result.Outcome != "" {
			out = result.Outcome
		}
		if result.Reason != "" {
			reason = result.Reason
		}
		if s.Kind == "text" && result.Outcome == "unknown" {
			result.Detail = verificationDetail(detailJSON(result.Detail), VerifyPending)
		}
		if raw := detailJSON(result.Detail); len(raw) > 0 {
			detail = string(raw)
		}
		if to == "done" {
			finish = now
		}
		if to == "sending" {
			start = now
		}
		r, e := c.ExecContext(ctx, `UPDATE sends SET state=?,outcome=?,reason=?,detail=?,prompt_id=NULLIF(?,''),text=CASE WHEN ?='done' THEN NULL ELSE text END,queued_completion=?,version=?,started_at=COALESCE(?,started_at),finished_at=? WHERE id=? AND state=? AND (state<>'done' OR (outcome='unknown' AND ?='done' AND ?<>'unknown'))`, to, out, reason, detail, result.PromptID, to, completion, v, start, finish, s.ID, s.State, to, result.Outcome)
		if e != nil {
			return e
		}
		n, _ := r.RowsAffected()
		if n == 0 {
			return nil
		}
		if s.Kind == "ask" && to == "done" && (result.Outcome == "delivered" || result.Outcome == "unconfirmed" || result.Outcome == "unknown") {
			_, e = c.ExecContext(ctx, "UPDATE asks SET spent_by=? WHERE id=? AND spent_by IS NULL", s.ID, str(s.Aim, "dialog"))
			recoverObserve = result.Outcome == "unconfirmed" || result.Outcome == "unknown"
		}
		if e == nil && (to == "queued" || s.State == "queued") {
			rows, err := c.QueryContext(ctx, "SELECT id FROM sends WHERE machine=? AND terminal=? AND state='queued' AND id<>? ORDER BY accepted_at,id", s.M, s.Term, s.ID)
			if err != nil {
				return err
			}
			var ids []int64
			for rows.Next() {
				var id int64
				if err = rows.Scan(&id); err != nil {
					rows.Close()
					return err
				}
				ids = append(ids, id)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			for _, id := range ids {
				version, err := store.Version(ctx, c)
				if err != nil {
					return err
				}
				if _, err = c.ExecContext(ctx, "UPDATE sends SET version=? WHERE id=? AND state='queued'", version, id); err != nil {
					return err
				}
			}
		}

		return e
	})
	if e == nil {
		if recoverObserve {
			ref := hub.AgentRef{M: s.M, Term: s.Term}
			if err := q.State.RecoverObserve(ctx, ref, str(s.Aim, "dialog")); err != nil {
				return err
			}
		}
		q.signal()
		q.publishQueued(s.M, s.Term)
		if to == "done" {
			q.Store.Checkpoint()
		}
	}
	return e
}
func (q *Queue) Cancel(ctx context.Context, device, rid string) (Send, error) {
	s, e := q.Query(ctx, device, rid)
	if e != nil {
		return s, e
	}
	if s.State == "none" {
		return s, Error("not_found")
	}
	l := q.getLane(s.M, s.Term)
	l.mu.Lock()
	defer l.mu.Unlock()
	s, e = q.Query(ctx, device, rid)
	if e != nil {
		return s, e
	}
	if s.State != "accepted" && s.State != "queued" {
		return s, Error("too_late")
	}
	e = q.transition(ctx, s, "done", coordapi.SendResult{Outcome: "cancelled"}, 0)
	if e != nil {
		return s, e
	}
	return q.Query(ctx, device, rid)
}

// Recover must run before serving. In-flight sends are never repeated.
func (q *Queue) Recover(ctx context.Context) error {
	rows, e := q.Store.DB.QueryContext(ctx, "SELECT "+cols+" FROM sends WHERE state<>'done' ORDER BY accepted_at,id")
	if e != nil {
		return e
	}
	var all []Send
	for rows.Next() {
		s, e := scan(rows)
		if e != nil {
			rows.Close()
			return e
		}
		all = append(all, s)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, s := range all {
		q.mu.Lock()
		q.recovered[s.ID] = true
		q.mu.Unlock()
		if s.State != "sending" && s.Kind == "ask" && time.Since(time.UnixMilli(s.Accepted)) > 5*time.Minute {
			e = q.transition(ctx, s, "done", coordapi.SendResult{Outcome: "expired", Reason: "held_too_long"}, 0)
		} else if s.State != "sending" && time.Since(time.UnixMilli(s.Accepted)) > q.Expiry {
			e = q.transition(ctx, s, "done", coordapi.SendResult{Outcome: "expired", Reason: "queued_too_long"}, 0)
		} else if s.State == "sending" {
			e = q.transition(ctx, s, "done", coordapi.SendResult{Outcome: "unknown", Reason: "hub_restart"}, 0)
		}
		if e != nil {
			return e
		}
		q.getLane(s.M, s.Term)
	}
	return nil
}
func (q *Queue) run(l *lane) {
	defer q.wg.Done()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-q.stop:
			return
		case <-l.wake:
		case <-tick.C:
		}
		q.step(l)
	}
}
func (q *Queue) step(l *lane) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ctx := q.ctx
	q.mu.Lock()
	closed := q.closed
	q.mu.Unlock()
	if closed || ctx.Err() != nil {
		return
	}
	rows, e := q.Store.DB.QueryContext(ctx, "SELECT "+cols+" FROM sends WHERE machine=? AND terminal=? AND state IN ('accepted','queued') ORDER BY CASE WHEN kind='interrupt' THEN 0 ELSE 1 END,accepted_at,id", l.m, l.t)
	if e != nil {
		return
	}
	var all []Send
	for rows.Next() {
		s, e := scan(rows)
		if e != nil {
			rows.Close()
			return
		}
		all = append(all, s)
	}
	rows.Close()
	a, exists, ready := q.State.Get(l.m, l.t)
	coord, up := q.Coords.Get(l.m)
	if a.Status == "working" || (!l.await.IsZero() && a.CompletionSeq > l.awaitCompletion) {
		l.await = time.Time{}
		l.idle = time.Time{}
	}
	headQueued := int64(0)
	for _, s := range all {
		if s.State == "queued" {
			headQueued = s.ID
			break
		}
	}
	for _, s := range all {
		if s.Kind == "ask" && time.Since(time.UnixMilli(s.Accepted)) > 5*time.Minute {
			q.transition(ctx, s, "done", coordapi.SendResult{Outcome: "expired", Reason: "held_too_long"}, 0)
			continue
		}
		if time.Since(time.UnixMilli(s.Accepted)) > q.Expiry {
			q.transition(ctx, s, "done", coordapi.SendResult{Outcome: "expired", Reason: "queued_too_long"}, 0)
			continue
		}
		if !ready || !up {
			q.mu.Lock()
			recovered := q.recovered[s.ID]
			q.mu.Unlock()
			if !up && !recovered && s.State == "accepted" {
				q.transition(ctx, s, "done", coordapi.SendResult{Outcome: "refused", Reason: "machine_unreachable"}, 0)
			}
			continue
		}
		if !exists {
			q.transition(ctx, s, "done", coordapi.SendResult{Outcome: "refused", Reason: "agent_gone"}, 0)
			continue
		}
		if a.Status == "working" {
			l.await = time.Time{}
			l.idle = time.Time{}
		} else if a.Status == "idle" || a.Status == "done" {
			if l.idle.IsZero() {
				l.idle = time.Now()
			}
		} else {
			l.idle = time.Time{}
		}
		if s.State == "queued" {
			if s.ID != headQueued {
				continue
			}
			if !(a.Status == "idle" || a.Status == "done") || time.Now().Before(l.await) || (a.CompletionSeq <= s.Completion && time.Since(l.idle) < 2*time.Second) {
				continue
			}
		}
		reason := ""
		targetOption := str(s.Payload, "option")
		semantic := str(s.Aim, "inputSha")
		ref := hub.AgentRef{M: s.M, Term: s.Term}
		dialog := str(s.Aim, "dialog")
		conv := str(s.Aim, "conv")
		confirmed := s.Aim["confirmMoved"] == true
		switch {
		case (s.Kind == "text" || s.Kind == "interrupt" && conv != "") && a.Conv == nil:
			reason = "no_session"
		case (s.Kind == "text" || s.Kind == "interrupt" && conv != "") && a.Conv != nil && conv != a.Conv.Key:
			reason = "session_changed"
		case s.Kind == "interrupt":
		case s.Kind == "text" && a.Status == "blocked" && confirmed:
			reason = "dialog_open"
		case s.Kind == "text" && s.State == "accepted" && (a.Status == "working" || time.Now().Before(l.await) || hasQueued(all) || a.Status == "blocked" && a.Ask != nil && dialog == a.Ask.ID):
			q.transition(ctx, s, "queued", coordapi.SendResult{}, a.CompletionSeq)
			continue
		case s.Kind == "text" && a.Status == "blocked":
			reason = "dialog_open"
		case s.Kind == "text" && a.Status == "unknown":
			reason = "status_unknown"
		case (s.Kind == "raw" || s.Kind == "keys" && dialog == "") && a.Status == "blocked":
			reason = "dialog_open"
		case s.Kind == "ask" || s.Kind == "keys" && dialog != "":
			var spent sql.NullInt64
			var closed sql.NullInt64
			e = q.Store.DB.QueryRowContext(ctx, "SELECT spent_by,closed_at FROM asks WHERE id=? AND machine=? AND terminal=?", dialog, s.M, s.Term).Scan(&spent, &closed)
			if e == nil && !spent.Valid && closed.Valid && semantic != "" && q.State.WasReleased(ref, dialog) {
				reason = "dialog_changed"
			} else if e != nil || spent.Valid || closed.Valid {
				reason = "dialog_gone"
			} else if a.Ask == nil {
				reason = "dialog_gone"
			} else if a.Ask.State == "unknown" {
				reason = "dialog_gone"
			} else if a.Ask.ID != dialog {
				reason = "dialog_changed"
			} else if s.Kind == "ask" && (semantic != a.Ask.InputSHA || a.Ask.Hold == nil && str(s.Aim, "hash") != a.Ask.Hash) {
				reason = "dialog_changed"
			}
		}

		if reason == "" && semantic != "" && a.Ask != nil && a.Ask.Hold == nil {
			var err error
			targetOption, err = q.State.ObserveOption(ref, dialog, targetOption)
			if err != nil || s.Text != "" || s.Payload["answers"] != nil {
				reason = "not_supported"
			}
		}
		if reason == "" && s.Kind == "ask" && a.Ask != nil && semantic == "" {
			found := false
			for _, option := range a.Ask.Options {
				if option.N == str(s.Payload, "option") {
					found = true
					if option.NeedsText && option.Clipped && s.Text != "" {
						reason = "answer_field_busy"
					}
					if option.NeedsText != (s.Text != "") || option.NeedsText && (!hub.HarnessFor(a.Kind).Caps.TypedAnswers || a.Ask.Kind != "question") {
						reason = "not_supported"
					}
				}
			}
			if !found {
				reason = "dialog_changed"
			}
		}
		if reason != "" {
			q.transition(ctx, s, "done", q.refusal(ctx, a, s, reason), 0)
			continue
		}
		if err := q.gateExisting(ctx, s); err != nil {
			q.transition(ctx, s, "done", coordapi.SendResult{Outcome: "refused", Reason: publicGateReason(err)}, 0)
			continue
		}
		if e = q.transition(ctx, s, "sending", coordapi.SendResult{}, 0); e != nil {
			return
		}
		s.State = "sending"
		if semantic != "" && a.Ask != nil && a.Ask.Hold != nil {
			res := coordapi.SendResult{Outcome: "refused", Reason: "dialog_gone"}
			if q.Approvals != nil {
				label := ""
				for _, option := range a.Ask.Options {
					if option.N == targetOption {
						label = option.Label
					}
				}
				l.mu.Unlock()
				res = q.Approvals.Decide(ctx, ref, dialog, s.Device, label, s.ID, decisionFor(s))
				l.mu.Lock()
			}
			if res.Outcome == "refused" {
				current, _, _ := q.State.Get(s.M, s.Term)
				if res.Reason == "dialog_gone" && q.State.WasReleased(ref, dialog) {
					res.Reason = "dialog_changed"
				}
				res = q.refusal(context.Background(), current, s, res.Reason)
			}
			_ = q.transition(context.Background(), s, "done", res, 0)
			return
		}
		params := coordapi.SendParams{Terminal: s.Term, SendID: fmt.Sprintf("s%d", s.ID), Op: s.Kind, Agent: a.Kind, Text: s.Text, Stable: str(s.Aim, "stable"), Exact: str(s.Aim, "exact"), Option: targetOption, Key: str(s.Payload, "key")}
		rawPayload, _ := json.Marshal(s.Payload)
		var payload coordapi.SendParams
		json.Unmarshal(rawPayload, &payload)
		params.Keys = payload.Keys
		params.Count = payload.Count
		params.Submit = payload.Submit
		params.ConfirmMoved = confirmed
		if conv != "" {
			params.Conv = &coordapi.Conversation{Key: conv, After: afterPrompt(s.Aim)}
			if s.Kind == "text" && !confirmed {
				q.allow(ctx, s, params.Conv)
			}
		}
		if dialog != "" && a.Ask != nil {
			params.Dialog = &coordapi.DialogAim{BlockSeq: uint64(a.StateSeq), Hash: a.Ask.Hash}
		}
		// Let cancellation reach the coordinator only after the hub shuts down. The
		// independent timer marks unknown while preserving serialization for late replies.
		result := make(chan struct {
			r coordapi.SendResult
			e error
		}, 1)
		go func() {
			var r coordapi.SendResult
			e := coord.Call(ctx, "input.send", params, &r)
			result <- struct {
				r coordapi.SendResult
				e error
			}{r, e}
		}()
		l.mu.Unlock()
		timer := time.NewTimer(q.Timeout)
		var res coordapi.SendResult
		var callErr error
		timedOut := false
		select {
		case x := <-result:
			res, callErr = x.r, x.e
		case <-timer.C:
			l.mu.Lock()
			q.transition(context.Background(), s, "done", coordapi.SendResult{Outcome: "unknown", Reason: "timeout"}, 0)
			l.mu.Unlock()
			timedOut = true
			x := <-result
			res, callErr = x.r, x.e
		}
		timer.Stop()
		l.mu.Lock()
		if callErr != nil {
			res = coordapi.SendResult{Outcome: "unknown", Reason: "coordinator_lost"}
		}
		if !validOutcome(res.Outcome) {
			res = coordapi.SendResult{Outcome: "unknown", Reason: "coordinator_lost"}
		}
		if res.Outcome == "busy" && !timedOut && s.Kind == "text" {
			q.transition(context.Background(), s, "queued", coordapi.SendResult{}, int64(res.CompletionSeq))
			return
		}
		if res.Outcome == "busy" {
			res = coordapi.SendResult{Outcome: "failed", Reason: "timeout_before_typing"}
		}
		if timedOut {
			s.State = "done"
			if res.Outcome == "unknown" {
				return
			}
		}
		// Only metadata is retained. Rich frames, dialog text and arbitrary coordinator
		// details are intentionally excluded from the send audit.
		if res.Frame != nil {
			var detail map[string]any
			json.Unmarshal(detailJSON(res.Detail), &detail)
			if detail == nil {
				detail = map[string]any{}
			}
			detail["hash"] = res.Frame.Hash
			detail["stable"] = res.Frame.Stable
			detail["dialogExact"] = res.Frame.DialogExact
			if q.OnFrame != nil {
				detail["rev"] = q.OnFrame(s.M, s.Term, hub.FrameFromCoordinator(*res.Frame))
			}
			res.Detail, _ = json.Marshal(detail)
		}
		res = q.prepareResult(context.Background(), s, res)
		q.transition(context.Background(), s, "done", res, 0)
		if s.Kind == "ask" && res.Outcome == "delivered" {
			var by string
			q.Store.DB.QueryRow("SELECT name FROM devices WHERE id=?", s.Device).Scan(&by)
			label := ""
			if a.Ask != nil {
				for _, option := range a.Ask.Options {
					if option.N == str(s.Payload, "option") {
						label = option.Label
						break
					}
				}
			}
			q.State.Answered(s.M, s.Term, str(s.Aim, "dialog"), by, label, s.Text != "")
		}
		if s.Kind == "text" && res.Outcome == "delivered" {
			l.awaitCompletion = a.CompletionSeq
			l.await = time.Now().Add(10 * time.Second)
			l.idle = time.Time{}
		}
		if res.Next != nil {
			a.Ask = hub.AskFromCoordinator(res.Next)
			a.Status = "blocked"
			a.StateSeq = int64(res.StateSeq)
			q.State.Observe(context.Background(), a)
		}
		return
	}
}
func validOutcome(s string) bool {
	return s == "busy" || s == "delivered" || s == "refused" || s == "mismatch" || s == "unconfirmed" || s == "failed" || s == "unknown"
}
func hasQueued(s []Send) bool {
	for _, x := range s {
		if x.State == "queued" {
			return true
		}
	}
	return false
}

var eventID = regexp.MustCompile(`^[0-9]+:[0-9]+$`)
var metadataHash = regexp.MustCompile(`^[0-9a-f]{32,64}$`)
var dialogID = regexp.MustCompile(`^dlg_[a-z2-7]+$`)

func safeDetail(raw json.RawMessage) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	out := map[string]any{}
	for _, k := range []string{"rev", "prompts", "at", "since"} {
		var n int64
		if json.Unmarshal(m[k], &n) == nil && n >= 0 {
			out[k] = n
		}
	}
	for _, k := range []string{"hash", "stable", "dialogExact"} {
		var s string
		if json.Unmarshal(m[k], &s) == nil && metadataHash.MatchString(s) {
			out[k] = s
		}
	}
	for _, k := range []string{"latest", "promptId"} {
		var s string
		if json.Unmarshal(m[k], &s) == nil && eventID.MatchString(s) {
			out[k] = s
		}
	}
	for _, k := range []string{"dialog", "next"} {
		var s string
		if json.Unmarshal(m[k], &s) == nil && dialogID.MatchString(s) {
			out[k] = s
		}
	}
	var key string
	if json.Unmarshal(m["key"], &key) == nil && len(key) <= 256 && !strings.ContainsAny(key, "\n\r\x00") {
		out["key"] = key
	}
	var from []string
	if json.Unmarshal(m["from"], &from) == nil {
		safe := []string{}
		for _, name := range from[:min(32, len(from))] {
			r := []rune(name)
			safe = append(safe, string(r[:min(64, len(r))]))
		}
		out["from"] = safe
	}
	var by string
	if json.Unmarshal(m["by"], &by) == nil {
		r := []rune(by)
		out["by"] = string(r[:min(64, len(r))])
	}
	if len(out) == 0 {
		return nil
	}
	b, _ := json.Marshal(out)
	return b
}
func (q *Queue) prepareResult(ctx context.Context, s Send, res coordapi.SendResult) coordapi.SendResult {
	allowed := map[string]bool{}
	for _, code := range strings.Fields("dialog_open conversation_moved session_changed agent_gone dialog_changed dialog_gone screen_changed input_busy status_unknown no_session machine_unreachable queue_full too_large not_supported answer_field_busy answer_not_focused answer_not_cleared answer_not_echoed answer_not_visible answer_not_settled held_too_long queued_too_long not_echoed not_submitted coordinator_lost hub_restart timeout herdr_error lock_timeout timeout_before_typing") {
		allowed[code] = true
	}
	if res.Reason != "" && !allowed[res.Reason] {
		res.Reason = ""
	}
	if res.PromptID != "" && !eventID.MatchString(res.PromptID) {
		res.PromptID = ""
	}
	if res.Reason == "conversation_moved" {
		var detail map[string]json.RawMessage
		json.Unmarshal(detailJSON(res.Detail), &detail)
		var prompts []struct {
			ID  string `json:"id"`
			Sha string `json:"sha"`
		}
		if json.Unmarshal(detail["prompts"], &prompts) == nil {
			from := []string{}
			for _, p := range prompts[:min(32, len(prompts))] {
				sha, e := hex.DecodeString(p.Sha)
				name := "terminal"
				if e == nil && len(sha) == 32 {
					q.Store.DB.QueryRowContext(ctx, `SELECT d.name FROM sends s JOIN devices d ON d.id=s.device_id
						WHERE s.machine=? AND s.conv_key=? AND s.kind='text' AND s.text_sha=?
						AND (s.prompt_id=? OR (s.prompt_id IS NULL AND s.outcome IN ('delivered','unconfirmed','unknown')
							AND COALESCE(json_extract(s.detail,'$.verification'),'') <> 'not_found'))
						ORDER BY s.prompt_id IS NOT NULL DESC, s.accepted_at DESC LIMIT 1`, s.M, str(s.Aim, "conv"), sha, p.ID).Scan(&name)
				}
				found := false
				for _, old := range from {
					if name == old {
						found = true
					}
				}
				if !found {
					from = append(from, name)
				}
			}
			if detail == nil {
				detail = map[string]json.RawMessage{}
			}
			detail["prompts"], _ = json.Marshal(len(prompts))
			detail["from"], _ = json.Marshal(from)
			res.Detail = detail
		}
	}
	res.Detail = safeDetail(detailJSON(res.Detail))
	return res
}
func (q *Queue) refusal(ctx context.Context, a hub.Agent, s Send, reason string) coordapi.SendResult {
	detail := map[string]any{}
	if (reason == "dialog_open" || reason == "dialog_changed") && a.Ask != nil {
		detail["dialog"] = a.Ask.ID
	}
	if reason == "session_changed" && a.Conv != nil {
		detail["key"] = a.Conv.Key
	}
	if reason == "dialog_gone" {
		var by string
		var at int64
		if q.Store.DB.QueryRowContext(ctx, "SELECT d.name,s.finished_at FROM asks a JOIN sends s ON s.id=a.spent_by JOIN devices d ON d.id=s.device_id WHERE a.id=?", str(s.Aim, "dialog")).Scan(&by, &at) == nil {
			detail["by"] = by
			detail["at"] = at
		}
	}
	b, _ := json.Marshal(detail)
	return coordapi.SendResult{Outcome: "refused", Reason: reason, Detail: safeDetail(b)}
}
func (q *Queue) allow(ctx context.Context, s Send, conv *coordapi.Conversation) {
	const limit = 32
	after := transcript.EventID{Off: -1}
	if conv.After != nil {
		var err error
		after, err = transcript.ParseID(*conv.After)
		if err != nil {
			return
		}
	}
	rows, e := q.Store.DB.QueryContext(ctx, `SELECT device_id, text_sha, prompt_id, json_extract(aim,'$.lastPrompt'), COALESCE(detail,'')
		FROM sends WHERE machine=? AND conv_key=? AND kind='text' AND outcome IN ('delivered','unconfirmed','unknown')
		AND (prompt_id IS NOT NULL OR (device_id=? AND accepted_at>?))
		ORDER BY accepted_at DESC, id DESC`, s.M, conv.Key, s.Device, time.Now().Add(-24*time.Hour).UnixMilli())
	if e != nil {
		return
	}
	defer rows.Close()
	receipts := make(map[coordapi.PromptReceipt]bool)
	for rows.Next() {
		var device, detail string
		var sha []byte
		var promptID, sendAfter sql.NullString
		if rows.Scan(&device, &sha, &promptID, &sendAfter, &detail) != nil {
			continue
		}
		if promptID.Valid {
			id, err := transcript.ParseID(promptID.String)
			if err == nil && id.Compare(after) > 0 && len(conv.Receipts) < limit {
				receipt := coordapi.PromptReceipt{PromptSha: coordapi.PromptSha{ID: id.String(), Sha: hex.EncodeToString(sha)}, Own: device == s.Device}
				if !receipts[receipt] {
					receipts[receipt] = true
					conv.Receipts = append(conv.Receipts, receipt)
				}
			}
		} else if len(conv.Allow) < limit && verification(json.RawMessage(detail)) != VerifyNotFound {
			anchor := transcript.EventID{Off: -1}
			var afterID *string
			if sendAfter.Valid {
				var err error
				anchor, err = transcript.ParseID(sendAfter.String)
				if err != nil {
					continue
				}
				id := anchor.String()
				afterID = &id
			}
			if anchor.Compare(after) >= 0 {
				conv.Allow = append(conv.Allow, coordapi.PromptAllowance{After: afterID, Sha: hex.EncodeToString(sha)})
			}
		}
		if len(conv.Receipts) == limit && len(conv.Allow) == limit {
			break
		}
	}
}

func (q *Queue) publishQueued(m, t string) {
	var n int
	if q.Store.DB.QueryRow("SELECT COUNT(*) FROM sends WHERE machine=? AND terminal=? AND state<>'done'", m, t).Scan(&n) == nil {
		q.State.SetQueued(m, t, n)
	}
}

func detailJSON(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	b, _ := json.Marshal(v)
	return b
}
func afterPrompt(aim map[string]any) *string {
	if s, ok := aim["lastPrompt"].(string); ok {
		return &s
	}
	return nil
}

func publicGateReason(err error) string {
	if err == Error("verification_pending") || err == Error("verification_required") {
		return err.Error()
	}
	return "machine_unreachable"
}
