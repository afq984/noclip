package boxes

// Messages the app sends to box agents (docs/design/api.md §2.9). Each is one
// box_sends record per device and rid.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/transcript"
)

// A box.send. Device is the authenticated one. Run is the agent's run as the
// app saw it at the tap, and Turn the one an Interrupt is aimed at. An answer has
// the ID of its Question, and Answers or one Text in place of them. A plan is a
// question that is approved, or answered with a Text.
type boxSend struct {
	Device, RID, Box, Agent, Kind, Run, Turn, Question, Text string

	Answers  []agentwire.Answer
	Approve  bool
	Blocks   []promptBlock
	Comments []transcript.Comment
	HeldMS   int64  // since the tap, new on each post
	Seen     *int64 // how many turns of the agent's had ended at the tap, as the app saw it
	sum      string // what an agent's repeat is compared by
	fault    string // why it is refused, found before a resume
}

// sendError is an error code for the app. Nothing is saved with it.
type sendError string

func (e sendError) Error() string { return string(e) }

var sendRID = regexp.MustCompile(`^b[0-9a-f]{64}$`)

func (s boxSend) valid() bool {
	return s.Device != "" && sendRID.MatchString(s.RID) && launch.ValidID(s.Box) && len(s.Agent) <= 64 && addressable(s.Agent) &&
		s.Run != "" && len(s.Run) <= 64 && len(s.Turn) <= 64 && len(s.Question) <= 128 && s.HeldMS >= 0 && clean(s.Text) &&
		!slices.ContainsFunc(s.Answers, func(a agentwire.Answer) bool { return !clean(a.Text) }) &&
		(s.Kind == "ask") == (s.Question != "") && (s.Kind == "ask" || s.Answers == nil && !s.Approve) &&
		(s.Kind == "text" || s.Comments == nil) && !slices.ContainsFunc(s.Comments, badComment) &&
		(s.Kind == "text" && s.Turn == "" && (s.Text != "" || len(s.Blocks) > 0 || len(s.Comments) > 0) ||
			s.Kind == "interrupt" && s.Turn != "" && s.Text == "" && s.Blocks == nil ||
			s.Kind == "ask" && s.Turn == "" && s.Blocks == nil && s.oneAnswer())
}

// oneAnswer says that an answer is in exactly one form.
func (s boxSend) oneAnswer() bool {
	if s.Approve {
		return s.Text == "" && s.Answers == nil
	}
	return (s.Text != "") != (len(s.Answers) > 0)
}

func clean(text string) bool { return utf8.ValidString(text) && !strings.ContainsFunc(text, control) }

// Text carries no control character but newline and tab (api.md §2.9).
func control(c rune) bool { return c == 127 || c < 32 && c != '\n' && c != '\t' }

// A retry is the same message if this is the same. HeldMS and Seen stay out. Each
// field is framed by its length.
func (s boxSend) digest() []byte {
	if s.sum != "" {
		return []byte(s.sum)
	}
	h := sha256.New()
	fields := []string{"noclip-box-send/1", s.Box, s.Agent, s.Kind, s.Run, s.Turn, s.Text}
	if s.Kind == "ask" { // the others keep the digest that is saved with them
		b, _ := json.Marshal(s.Answers)
		fields = append(fields, s.Question, string(b))
	}
	if s.Approve {
		fields = append(fields, "approve")
	}
	if len(s.Comments) > 0 {
		b, _ := json.Marshal(withoutSource(s.Comments))
		fields = append(fields, "comments", string(b))
	}
	for _, field := range fields {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(field))))
		h.Write([]byte(field))
	}
	h.Write(promptDigest(s.Blocks))
	return h.Sum(nil)
}

// A saved record. A reason means the message is finished without having been
// written: refused at once, or a hold that was discarded. HubID is its request,
// zero if it was refused at once.
type sendRecord struct {
	Version, At int64
	HubID       uint64
	Reason      string
	Again       bool // it was saved before this post of it
}

// savedSend finds what this device already saved under the rid. Another message
// under it is a conflict, and changes nothing.
func savedSend(ctx context.Context, c interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, s boxSend) (out sendRecord, found bool, err error) {
	var digest []byte
	err = c.QueryRowContext(ctx, `SELECT req_sha,version,at,coalesce(hub_id,0),coalesce(reason,'') FROM box_sends
		WHERE device_id=? AND rid=?`, s.Device, s.RID).Scan(&digest, &out.Version, &out.At, &out.HubID, &out.Reason)
	if errors.Is(err, sql.ErrNoRows) {
		return out, false, nil
	}
	if err == nil && !bytes.Equal(digest, s.digest()) {
		return sendRecord{}, false, sendError("rid_conflict")
	}
	return out, err == nil, err
}

// target finds the run a message is aimed at. A reason is a refusal for good,
// which the hub's own records prove. An old run is never redirected. "Not now"
// is a sendError. open says the box's router is taking work.
func target(ctx context.Context, c *sql.Conn, s boxSend, open bool) (k child, reason string, err error) {
	var harness, disposition, startup string
	var usable, faulted, running bool
	k.Box = s.Box
	// A starting run has no process yet.
	err = c.QueryRowContext(ctx, `SELECT d.job,d.harness,d.disposition,s.instance,s.start_id,coalesce(s.process,0),
		coalesce(p.startup,''),
		coalesce(p.input_state='open' AND p.exit_code IS NULL AND p.exit_unknown=0 AND p.forget_state='kept',0),
		EXISTS (SELECT 1 FROM box_stream_ranges f WHERE f.box=s.box AND f.instance=s.instance
			AND f.process=s.process AND f.kind='fault'),
		b.phase='running' AND EXISTS (SELECT 1 FROM box_instances i WHERE i.box=s.box AND i.instance=s.instance
			AND i.retired_at IS NULL)
		FROM box_drivers d JOIN box_starts s USING(box,job,agent,harness) JOIN boxes b ON b.id=s.box
		LEFT JOIN box_processes p ON p.box=s.box AND p.instance=s.instance AND p.process=s.process
		WHERE d.box=? AND d.agent=?`, s.Box, s.Agent).Scan(&k.Job, &harness, &disposition, &k.Instance, &k.ID, &k.Process,
		&startup, &usable, &faulted, &running)
	// The order is the mock hub's (web/shared/mock-box-hub.ts, refusal): an
	// agent that isn't running is gone, whatever run the message names.
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return child{}, "agent_gone", nil
	case err != nil:
	case disposition == "ended" || disposition == "unknown" || disposition == "live" && (!usable || startup == "failed"):
		reason = "agent_gone"
	case k.Job != s.Run:
		reason = "run_changed"
	case !open || !running:
		err = sendError("box_unavailable")
	// The user's message is held for a run with no process yet, as the one a
	// start takes is: it goes in once there is one, and ends with the run.
	case disposition == "starting" && (s.Kind != "text" || fromAgent(s.Device)):
		err = sendError("agent_starting")
	case faulted:
		reason = "agent_suspended"
	case !codecs[harness].offered:
		reason = "not_supported"
	}
	return k, reason, err
}

// Limits advertised in welcome.limits.
type sendLimits struct {
	Text, PerAgent int
	Files          *Attachments // nil while uploads are off
}

// A message held on the device for longer than this has expired (api.md §2.9).
const sendMaxHeld = 30 * 60 * 1000 // ms

var errRevoked = errors.New("device revoked")

// A message goes with its device's request. An Interrupt's still lacks the turn, and
// an answer's the question too.
func (s boxSend) request() request {
	q := request{Source: s.Device, Key: "send/" + s.RID, Kind: s.Kind}
	switch s.Kind {
	case "text":
		q.Kind = "message"
	case "ask":
		q.Kind = "answer"
	}
	return q
}

// A revoked device saves no message.
func paired(ctx context.Context, c *sql.Conn, device string) error {
	var id string
	err := c.QueryRowContext(ctx, "SELECT id FROM devices WHERE id=? AND revoked_at IS NULL", device).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errRevoked
	}
	return err
}

// saveSend writes a message's record and, unless it is refused for good, the
// held request for the run.
func saveSend(ctx context.Context, c *sql.Conn, s boxSend, k child, reason string, line inputLine) (out sendRecord, err error) {
	var held uint64
	if reason == "" {
		if line.LineVersion, err = settled(ctx, c, s.Box, k.Job, line, false); err != nil {
			return out, err
		}
		w := input{child: k, request: s.request(), inputLine: line, LineBytes: len(line.Body), State: "held",
			digest: promptDigest([]promptBlock{{Kind: "text", Data: []byte(s.Text)}})}
		if err := insertRequest(ctx, c, &w); err != nil {
			return out, err
		}
		if s.Seen != nil {
			if err := unseen(ctx, c, w, *s.Seen); err != nil {
				return out, err
			}
		}
		if model := namedModel(s.Text); model != "" && line.LineVersion == claude.LineVersion {
			if err := choose(ctx, c, w, "model", model); err != nil {
				return out, err
			}
		}
		held = w.HubID
	}
	return recordSend(ctx, c, s, held, reason)
}

// recordSend writes the record of a message, whose request hubID is, or which is
// refused for good.
func recordSend(ctx context.Context, c *sql.Conn, s boxSend, hubID uint64, reason string) (out sendRecord, err error) {
	// A delayed refusal must not put back a send after its box is gone.
	if disposable.MatchString(s.Box) {
		var present bool
		if err := c.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM boxes WHERE id=? AND phase<>'deleting')", s.Box).Scan(&present); err != nil {
			return out, err
		}
		if !present {
			return out, sendError("not_found")
		}
	}
	out.HubID, out.Reason, out.At = hubID, reason, time.Now().UnixMilli()
	if out.Version, err = store.Version(ctx, c); err != nil {
		return out, err
	}
	_, err = c.ExecContext(ctx, `INSERT INTO box_sends(device_id,rid,req_sha,box,agent,kind,hub_id,reason,accepted_at,at,version)
		VALUES(?,?,?,?,?,?,nullif(?,0),nullif(?,''),?,?,?)`,
		s.Device, s.RID, s.digest(), s.Box, s.Agent, s.request().Kind, out.HubID, out.Reason, out.At, out.At, out.Version)
	return out, err
}

// An agent's open messages from one kind of sender: those held for its run, one
// being written, and those of which it hasn't said that it has them, as the app
// counts them. Of the written ones only the last 100 are looked at. A send's
// request key begins "send/". The kind is the source up to its colon: "" for the
// user's devices, which have none.
const openSends = `SELECT (SELECT count(*) FROM box_requests INDEXED BY box_request_held
	WHERE box=?1 AND job=?2 AND state='held' AND request_key GLOB 'send/*'
	AND substr(source,1,instr(source,':'))=?5) +
	(SELECT count(*) FROM (SELECT i.outcome,` + sentReceipts + ` AS said
		FROM box_inputs i JOIN box_requests r USING(box,source,request_key)
		WHERE i.box=?1 AND i.instance=?3 AND i.process=?4 AND r.kind='message' AND i.request_key GLOB 'send/*'
		AND substr(i.source,1,instr(i.source,':'))=?5
		ORDER BY i.input_id DESC LIMIT 100)
	WHERE outcome='pending' OR outcome='written' AND said=0)`

// sendChanged gives an app's message a new version in the transaction that
// changed its state, so that the app reads it again. Only a discarded one has a
// reason, and an Interrupt that wasn't written. Other requests have no such record.
func sendChanged(ctx context.Context, c *sql.Conn, w input, reason string) error {
	if !strings.HasPrefix(w.Key, "send/") {
		return nil
	}
	version, err := store.Version(ctx, c)
	if err != nil {
		return err
	}
	return changeOne(ctx, c, `UPDATE box_sends SET reason=nullif(?1,''),at=?2,version=?3 WHERE box=?4 AND hub_id=?5
		AND (?1<>'')=EXISTS (SELECT 1 FROM box_requests WHERE box=?4 AND hub_id=?5
			AND (state='discarded' OR ?1='turn_changed' AND kind='interrupt'))`,
		reason, time.Now().UnixMilli(), version, w.Box, w.HubID)
}

// unsettled are the app's messages and noclip's notices to runs that go on, which nothing says the
// harness has. It starts from those runs, as the box's others are many.
const unsettled = `SELECT r.request_key,r.hub_id,CASE WHEN r.state<>'held' THEN ''
		WHEN s.process IS NULL THEN 'not_written' ELSE 'agent_gone' END
	FROM (SELECT DISTINCT job FROM box_drivers WHERE box=?1 AND disposition<>'ended') d
	CROSS JOIN box_starts s ON s.box=?1 AND s.job=d.job AND s.instance=?2 AND ?3 IN ('',s.job)
	CROSS JOIN box_requests r INDEXED BY box_request_job ON r.box=?1 AND r.job=s.job AND (r.request_key GLOB 'send/*' OR r.request_key GLOB 'notice/*')
	LEFT JOIN box_inputs i ON i.box=?1 AND i.source=r.source AND i.request_key=r.request_key
	WHERE (r.state='held' AND NOT (?3='' AND ` + fromNoclip + `)
		OR i.outcome='pending' OR i.outcome='written' AND NOT EXISTS (SELECT 1 ` + receiptEvents + ` AND ` + receiptBit + `<>0))
	ORDER BY r.hub_id`

// keptSends moves what agents and noclip have held for an agent's earlier runs
// to the run that is now ready. Their hub IDs are older than any later
// message's, so they go in first.
const keptSends = `UPDATE box_requests AS r SET job=?2 WHERE box=?1 AND state='held' AND job<>?2
	AND job IN (SELECT job FROM box_starts WHERE box=?1
		AND agent=(SELECT agent FROM box_starts WHERE box=?1 AND job=?2)) AND ` + fromNoclip

// fromNoclip says that a request r is one that no app has: another agent's
// message or noclip's notice.
const fromNoclip = `(r.source GLOB 'agent:*' OR r.request_key GLOB 'notice/*')`

// endSends gives the app's messages to runs that end their last state, in the
// transaction that ends the runs and before their drivers say so: all of an
// instance, or the one of a job. Where a whole instance goes, as when its box
// stops, what agents and noclip have held stays for the receiver's next run
// (keptSends): the senders stop with it, so none could be told. A run that ends
// by itself drops them, and their sender hears. One still held is discarded, and reads
// not_written if its run never had a process. Of one being written nobody can
// tell whether it arrived. The caller saves that. One that was written and got
// no receipt won't get any more.
func endSends(ctx context.Context, c *sql.Conn, id, instance, job string) error {
	rows, err := c.QueryContext(ctx, unsettled, id, instance, job)
	if err != nil {
		return err
	}
	defer rows.Close()
	type ending struct {
		input
		reason string
	}
	var all []ending
	for rows.Next() {
		var w ending
		w.Box = id
		if err := rows.Scan(&w.Key, &w.HubID, &w.reason); err != nil {
			return err
		}
		all = append(all, w)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, w := range all {
		if w.reason != "" {
			if err := undelivered(ctx, c, id, w.HubID, takesNoMore); err != nil {
				return err
			}
			if err := changeOne(ctx, c, "UPDATE box_requests SET state='discarded',body=NULL WHERE box=? AND hub_id=?", id, w.HubID); err != nil {
				return err
			}
		}
		if err := sendChanged(ctx, c, w.input, w.reason); err != nil {
			return err
		}
	}
	return nil
}

// dropHolds discards the messages that no agent will take any more: its run
// has ended or is suspended, or the device that sent it was unpaired.
func (r records) dropHolds(ctx context.Context, box string) error {
	old, err := r.oldHolds(ctx, box)
	for _, w := range old {
		var reason string
		if err := r.db.DB.QueryRowContext(ctx, `SELECT CASE WHEN `+revokedHold+` THEN 'device_revoked'
			WHEN `+holdRuns+` THEN 'agent_suspended' ELSE 'agent_gone' END
			FROM box_requests r JOIN box_starts s USING(box,job) WHERE r.box=? AND r.hub_id=?`, w.Box, w.HubID).Scan(&reason); err != nil {
			return err
		}
		if err := r.discardHeld(ctx, w, reason); err != nil {
			return err
		}
	}
	return err
}

// send admits a box.send, and wakes the live loop, which sends a message. An
// Interrupt and an answer are sent at once.
func (m *Manager) send(ctx context.Context, s boxSend, limits sendLimits) (sendRecord, error) {
	db, ctx, r, done := m.taking(ctx, s.Box)
	defer done()
	if db.db == nil {
		return sendRecord{}, errStale
	}
	defer m.Wake(s.Box)
	if s.Kind == "interrupt" {
		return r.atOnce(ctx, db, s, nil)
	}
	var out sendRecord
	var err error
	if s.Kind != "ask" {
		out, err = db.admit(ctx, s, r, limits)
	} else if !s.valid() {
		err = sendError("bad_request")
	} else if a, e := db.replyTo(ctx, s, limits.Text); e != nil {
		err = e
	} else {
		out, err = r.atOnce(ctx, db, s, &a)
	}
	if err == nil && out.Reason == "" && !out.Again {
		m.bound.userWrote(s.Box + "/" + s.Agent)
	}
	return out, err
}

// taking returns the router of a box that takes work, which it does once its
// router has recovered, and else none. Registering the call makes shutdown wait for it.
func (m *Manager) taking(ctx context.Context, box string) (records, context.Context, *router, func()) {
	m.mu.Lock()
	db, r := m.store, m.routers[box]
	m.mu.Unlock()
	if db != nil && r != nil {
		if call, done, err := r.begin(ctx, true); err == nil {
			return records{db}, call, r, done
		}
	}
	return records{db}, ctx, nil, func() {}
}

// admit saves a message in one transaction, as refused for good or as a hold
// for the run it names. With an error nothing is saved. The order of answers is
// the mock hub's (web/shared/mockhub.ts, accept and decideBox).
func (r records) admit(ctx context.Context, s boxSend, router *router, limits sendLimits) (out sendRecord, err error) {
	if !s.valid() || s.Kind != "text" {
		return out, sendError("bad_request")
	}
	onChange := slices.ContainsFunc(s.Comments, func(c transcript.Comment) bool { return c.Change != nil })
	// noted is the message as the agent gets it: the comments written out under
	// the words, and under those the files' note.
	noted, fits := s, commentsFit(s.Text, s.Comments)
	if len(s.Comments) > 0 && fits {
		noted.Text = withComments(s.Text, s.Comments)
	}
	harness, err := r.harnessOf(ctx, s.Box, s.Agent)
	if err != nil {
		return out, err
	}
	// The line is made before the transaction, which holds the store's only connection.
	var line inputLine
	if len(s.Text) <= limits.Text && len(s.Blocks) == 0 && fits {
		if line, err = noted.lineFor(harness); err != nil {
			return out, err
		}
	}
	var ids []string
	takes := limits.Files != nil && report(harness).Files
	if len(s.Blocks) > 0 && takes {
		var ok bool
		if ids, ok = attached(s.Blocks); !ok {
			return out, sendError("bad_request")
		}
	}
	// A first pass can answer a repeat or refuse the message. If it needs
	// copies, release the store's only connection and then check everything
	// again before saving. No input is held before all copies are ready.
	var copies *Attachments
	var pending []transcript.File
	var failed string
	save := func(c *sql.Conn) error {
		if err := paired(ctx, c, s.Device); err != nil {
			return err
		}
		var found bool
		var err error
		if out, found, err = savedSend(ctx, c, s); err != nil || found {
			out.Again = found
			return err
		}
		k, reason, err := target(ctx, c, s, router != nil)
		if err != nil {
			return err
		}
		if reason == "" {
			var n int
			if err := c.QueryRowContext(ctx, openSends, k.Box, k.Job, k.Instance, k.Process, "").Scan(&n); err != nil {
				return err
			}
			if n >= limits.PerAgent {
				if ok, err := awaits(ctx, c, k, s.Device, s.Seen); err != nil {
					return err
				} else if !ok {
					return sendError("queue_full")
				}
			}
		}
		// The message's own faults come before the target's, blocks after.
		switch {
		case s.HeldMS > sendMaxHeld:
			reason = "held_too_long"
		case len(s.Text) > limits.Text:
			reason = "too_large"
		case s.fault != "": // found before a resume, which therefore didn't happen
			reason = s.fault
		case reason == "" && !takes && (len(s.Blocks) > 0 || onChange || s.Box == launch.HostID && len(s.Comments) > 0):
			reason = "not_supported"
		case reason == "" && !fits:
			reason = "too_large"
		}
		var files []transcript.File
		if reason == "" && ids != nil {
			if failed != "" {
				reason = failed
			} else if copies == nil {
				pending, reason, err = limits.Files.uploads(ctx, c, s.Device, ids)
				if err != nil || reason == "" {
					return err
				}
			}
		}
		if reason == "" && copies != nil {
			if files, reason, err = limits.Files.take(ctx, c, s.Device, ids); err != nil {
				return err
			}
			if reason == "" {
				noted.Text = copies.note(noted.Text, files)
				if line, err = noted.lineFor(harness); err != nil {
					return err
				}
			}
		}
		if reason == "" {
			if err := checkRevisions(ctx, c, s); err != nil {
				return err
			}
		}
		if out, err = saveSend(ctx, c, s, k, reason, line); err != nil || reason != "" {
			return err
		}
		if len(s.Comments) > 0 {
			if err := saveComments(ctx, c, s, noted.Text); err != nil {
				return err
			}
		}
		return saveFiles(ctx, c, s.Box, s.Device, s.request().Key, files)
	}
	err = r.db.Tx(ctx, save)
	if err == nil && pending != nil {
		copies, failed, err = limits.Files.give(ctx, router, pending)
		if err == nil {
			err = r.db.Tx(ctx, save)
		}
	}
	if err != nil {
		return sendRecord{}, err
	}
	return out, nil
}

var modelMessage = regexp.MustCompile(`^/model\s+(\S+)\s*$`)

// namedModel is the model that a message chooses, if it takes effect, or "". Claude
// Code only tells the ID of the model in use, and "opusplan" is two.
func namedModel(text string) string {
	if m := modelMessage.FindStringSubmatch(text); m != nil && claude.Word(m[1]) {
		return m[1]
	}
	return ""
}
