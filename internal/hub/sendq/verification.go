package sendq

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/proto"
)

// Verification is durable metadata on an unknown send, never an input retry.
// Even legacy unknown rows without metadata are gated until a successful probe.
type Verification string

const (
	VerifyPending   Verification = "pending"
	VerifyNotFound  Verification = "not_found"
	VerifyExhausted Verification = "exhausted"
	VerifyFailed    Verification = "failed"
)

func verification(raw json.RawMessage) Verification {
	var d struct {
		Verification Verification `json:"verification"`
	}
	json.Unmarshal(raw, &d)
	switch d.Verification {
	case VerifyNotFound, VerifyExhausted, VerifyFailed:
		return d.Verification
	}
	return VerifyPending
}
func verificationDetail(raw json.RawMessage, v Verification) json.RawMessage {
	var d map[string]json.RawMessage
	json.Unmarshal(raw, &d)
	if d == nil {
		d = map[string]json.RawMessage{}
	}
	d["verification"], _ = json.Marshal(v)
	b, _ := json.Marshal(d)
	return b
}
func (q *Queue) setVerification(ctx context.Context, s Send, v Verification) error {
	err := q.Store.Tx(ctx, func(c *sql.Conn) error {
		var detail sql.NullString
		err := c.QueryRowContext(ctx, "SELECT detail FROM sends WHERE id=? AND kind='text' AND outcome='unknown'", s.ID).Scan(&detail)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		raw := verificationDetail(json.RawMessage(detail.String), v)
		if string(raw) == detail.String {
			return nil
		}
		version, err := store.Version(ctx, c)
		if err != nil {
			return err
		}
		_, err = c.ExecContext(ctx, "UPDATE sends SET detail=?,version=? WHERE id=? AND outcome='unknown'", string(raw), version, s.ID)
		return err
	})
	if err == nil {
		q.signal()
	}
	return err
}
func waitVerification(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// StartReconcile lets the agents stream continue while orphan checks back off.
func (q *Queue) StartReconcile(ctx context.Context, m string) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.wg.Add(1)
	q.mu.Unlock()
	go func() { defer q.wg.Done(); _ = q.Reconcile(ctx, m) }()
}
func (q *Queue) claimVerification(id int64) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.verifying[id] {
		return false
	}
	q.verifying[id] = true
	return true
}
func (q *Queue) releaseVerification(id int64) { q.mu.Lock(); delete(q.verifying, id); q.mu.Unlock() }

// Verify schedules an explicit recheck. It never grants a force-send bypass.
func (q *Queue) Verify(ctx context.Context, device, rid string) (Send, error) {
	s, err := q.Query(ctx, device, rid)
	if err != nil {
		return s, err
	}
	if s.State == "none" {
		return s, Error("not_found")
	}
	if s.Kind != "text" || s.Outcome != "unknown" {
		return s, Error("too_late")
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return s, Error("bad_request")
	}
	q.wg.Add(1)
	q.mu.Unlock()
	// Claim and persist pending before acknowledging, so the UI cannot act on a
	// previous not_found result while a new verification is running.
	if !q.claimVerification(s.ID) {
		q.wg.Done()
		return q.Query(ctx, device, rid)
	}
	l := q.getLane(s.M, s.Term)
	l.mu.Lock()
	err = q.setVerification(ctx, s, VerifyPending)
	l.mu.Unlock()
	if err != nil {
		q.releaseVerification(s.ID)
		q.wg.Done()
		return s, err
	}
	go func() { defer q.wg.Done(); defer q.releaseVerification(s.ID); _ = q.verifyUnknown(q.ctx, s) }()
	return q.Query(ctx, device, rid)
}

// Reconcile probes unknown text only. The six waits sum to 15.5 seconds, covering
// the coordinator's 12-second completion window plus margin; calls have 5s limits.
func (q *Queue) Reconcile(ctx context.Context, m string) error {
	rows, err := q.Store.DB.QueryContext(ctx, "SELECT "+cols+" FROM sends WHERE machine=? AND kind='text' AND outcome='unknown' AND finished_at>? ORDER BY accepted_at,id", m, time.Now().Add(-10*time.Minute).UnixMilli())
	if err != nil {
		return err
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
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var first error
	for _, s := range all {
		if !q.claimVerification(s.ID) {
			continue
		}
		err = q.verifyUnknown(ctx, s)
		q.releaseVerification(s.ID)
		if err != nil && first == nil {
			first = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return first
}
func (q *Queue) verifyUnknown(parent context.Context, s Send) (resultErr error) {
	defer func() {
		if resultErr != nil {
			l := q.getLane(s.M, s.Term)
			l.mu.Lock()
			_ = q.setVerification(context.Background(), s, VerifyFailed)
			l.mu.Unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()
	// Verification stops promptly on shutdown, independently of input-send grace.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-q.stop:
			cancel()
		case <-done:
		case <-ctx.Done():
		}
	}()
	l := q.getLane(s.M, s.Term)
	for attempt := 0; ; attempt++ {
		l.mu.Lock()
		current, err := q.Query(ctx, s.Device, s.RID)
		if err != nil {
			l.mu.Unlock()
			return err
		}
		if current.Outcome != "unknown" {
			l.mu.Unlock()
			return nil
		}
		s = current
		if attempt == 0 {
			if err = q.setVerification(ctx, s, VerifyPending); err != nil {
				l.mu.Unlock()
				return err
			}
		}
		coord, up := q.Coords.Get(s.M)
		if !up {
			q.setVerification(context.Background(), s, VerifyFailed)
			l.mu.Unlock()
			return Error("machine_unreachable")
		}
		rs, err := q.Store.DB.QueryContext(ctx, "SELECT prompt_id FROM sends WHERE machine=? AND conv_key=? AND prompt_id IS NOT NULL", s.M, str(s.Aim, "conv"))
		if err != nil {
			q.setVerification(context.Background(), s, VerifyFailed)
			l.mu.Unlock()
			return err
		}
		exclude := []string{}
		for rs.Next() {
			var id string
			if err = rs.Scan(&id); err != nil {
				break
			}
			exclude = append(exclude, id)
		}
		if err == nil {
			err = rs.Err()
		}
		rs.Close()
		if err != nil {
			q.setVerification(context.Background(), s, VerifyFailed)
			l.mu.Unlock()
			return err
		}
		callCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		var result coordapi.VerifyResult
		err = coord.Call(callCtx, "input.verify", coordapi.VerifyParams{Terminal: s.Term, Conv: coordapi.Conversation{Key: str(s.Aim, "conv"), After: afterPrompt(s.Aim)}, Sha: hex.EncodeToString(s.TextSHA), Exclude: exclude}, &result)
		stop()
		if err == nil {
			if result.Found {
				if !eventID.MatchString(result.PromptID) {
					err = q.setVerification(ctx, s, VerifyFailed)
				} else {
					err = q.transition(ctx, s, "done", coordapi.SendResult{Outcome: "delivered", PromptID: result.PromptID}, 0)
				}
			} else {
				err = q.setVerification(ctx, s, VerifyNotFound)
			}
			l.mu.Unlock()
			return err
		}
		var protocolErr *proto.Error
		busy := errors.As(err, &protocolErr) && protocolErr.Code == "in_progress"
		if !busy {
			q.setVerification(context.Background(), s, VerifyFailed)
			l.mu.Unlock()
			return err
		}
		if attempt >= len(q.VerifyBackoff) {
			err = q.setVerification(ctx, s, VerifyExhausted)
			l.mu.Unlock()
			return err
		}
		delay := q.VerifyBackoff[attempt]
		l.mu.Unlock()
		if err = q.VerifyWait(ctx, delay); err != nil {
			l.mu.Lock()
			q.setVerification(context.Background(), s, VerifyFailed)
			l.mu.Unlock()
			return err
		}
	}
}

// Matching content cannot race an orphan, even under a new rid or from another
// device. Only a completed negative probe permits the owner's explicit resendOf.
func verificationGate(ctx context.Context, c *sql.Conn, device string, r Request, sha []byte) error {
	if r.Kind != "text" && r.Kind != "raw" {
		if r.ResendOf != "" {
			return Error("bad_request")
		}
		return nil
	}
	rows, err := c.QueryContext(ctx, "SELECT device_id,rid,COALESCE(detail,'') FROM sends WHERE machine=? AND terminal=? AND kind='text' AND outcome='unknown' AND text_sha=? AND (?='raw' OR conv_key=?)", r.M, r.Term, sha, r.Kind, str(r.Aim, "conv"))
	if err != nil {
		return err
	}
	type old struct{ device, rid, detail string }
	var matches []old
	for rows.Next() {
		var o old
		if err = rows.Scan(&o.device, &o.rid, &o.detail); err != nil {
			rows.Close()
			return err
		}
		matches = append(matches, o)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	ownAbsent, sourceFound := false, false
	for _, o := range matches {
		v := verification(json.RawMessage(o.detail))
		if v != VerifyNotFound {
			if v == VerifyPending {
				return Error("verification_pending")
			}
			return Error("verification_required")
		}
		if o.device == device {
			ownAbsent = true
			if o.rid == r.ResendOf {
				sourceFound = true
			}
		}
	}
	if r.ResendOf != "" && !sourceFound {
		return Error("verification_required")
	}
	if ownAbsent && !sourceFound {
		return Error("verification_required")
	}
	return nil
}
func (q *Queue) gateExisting(ctx context.Context, s Send) error {
	return q.Store.Tx(ctx, func(c *sql.Conn) error {
		return verificationGate(ctx, c, s.Device, Request{M: s.M, Term: s.Term, Kind: s.Kind, Aim: s.Aim, ResendOf: str(s.Payload, "resendOf")}, s.TextSHA)
	})
}
