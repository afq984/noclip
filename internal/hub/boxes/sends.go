package boxes

// Messages the app sends to box agents (docs/design/api.md §2.9). Each is one
// box_sends record per device and rid, apart from the terminal send queue.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/box/launch"
)

// A box.send. Device is the authenticated one. Run is the agent's run as the
// app saw it at the tap, and Turn the one an Interrupt is aimed at.
type boxSend struct {
	Device, RID, Box, Agent, Kind, Run, Turn, Text string
	Blocks                                         []promptBlock
	HeldMS                                         int64 // since the tap, new on each post
}

// sendError is an error code for the app. Nothing is saved with it.
type sendError string

func (e sendError) Error() string { return string(e) }

var sendRID = regexp.MustCompile(`^b[0-9a-f]{64}$`)

func (s boxSend) valid() bool {
	return s.Device != "" && sendRID.MatchString(s.RID) && launch.ValidID(s.Box) && len(s.Agent) <= 64 && addressable(s.Agent) &&
		s.Run != "" && len(s.Run) <= 64 && len(s.Turn) <= 64 && s.HeldMS >= 0 && utf8.ValidString(s.Text) &&
		!strings.ContainsFunc(s.Text, control) &&
		(s.Kind == "text" && s.Turn == "" && (s.Text != "" || len(s.Blocks) > 0) ||
			s.Kind == "interrupt" && s.Turn != "" && s.Text == "" && s.Blocks == nil)
}

// Text carries no control character but newline and tab (api.md §2.9).
func control(c rune) bool { return c == 127 || c < 32 && c != '\n' && c != '\t' }

// A retry is the same message if this is the same. HeldMS stays out. Each
// field is framed by its length.
func (s boxSend) digest() []byte {
	h := sha256.New()
	for _, field := range []string{"noclip-box-send/1", s.Box, s.Agent, s.Kind, s.Run, s.Turn, s.Text} {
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
}

// savedSend finds what this device already saved under the rid. Another message
// under it is a conflict, and changes nothing.
func savedSend(ctx context.Context, c *sql.Conn, s boxSend) (out sendRecord, found bool, err error) {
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
	case disposition == "starting":
		err = sendError("agent_starting")
	case faulted:
		reason = "agent_suspended"
	case harness != "claude":
		reason = "not_supported"
	}
	return k, reason, err
}
