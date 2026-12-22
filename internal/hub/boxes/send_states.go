package boxes

import (
	"context"

	"github.com/afq984/noclip/internal/hub/store"
)

// SendState is what the app is told about one of its messages to a box agent, a
// box.send.state (docs/design/api.md §2.9). It's worked out from the records on
// each read. Whatever changes it gives the message a new version in the same
// transaction (sendChanged).
type SendState struct {
	RID, Kind              string
	Version, At            int64
	State, Outcome, Reason string
	Receipt                []string
}

// The receipts in the order the app gets them, each a bit of sentReceipts.
var receipts = []string{"acknowledged", "started", "refused", "cancelled", "discarded"}

const saidStarted, saidRefused = 1 << 1, 1 << 2

// sentReceipts is what the harness said of a request r. An ID it only lists as
// in a turn is no receipt.
const sentReceipts = `(SELECT coalesce(sum(DISTINCT CASE e.kind||' '||CASE WHEN json_valid(CAST(e.payload AS TEXT))
		THEN coalesce(CAST(e.payload AS TEXT)->>'state',CAST(e.payload AS TEXT)->>'list','') ELSE '' END
	WHEN 'receipt queued' THEN 1 WHEN 'receipt started' THEN 2 WHEN 'receipt refused' THEN 4
	WHEN 'receipt cancelled' THEN 8 WHEN 'listed cancelled' THEN 8 WHEN 'receipt discarded' THEN 16 ELSE 0 END),0)
	FROM box_events e INDEXED BY box_event_match WHERE e.box=r.box AND e.matched_hub_id=r.hub_id
	AND e.decision='applied' AND e.kind IN ('receipt','listed'))`

// runGoing says that the run of a request r may still say something about it.
const runGoing = `EXISTS (SELECT 1 FROM box_drivers d WHERE d.box=r.box AND d.job=r.job AND d.disposition<>'ended')`

const sendStates = `SELECT m.rid,m.kind,m.version,m.at,coalesce(m.reason,''),coalesce(r.state,''),coalesce(i.outcome,''),
	` + sentReceipts + `,` + runGoing + `
	FROM box_sends m LEFT JOIN box_requests r ON r.box=m.box AND r.hub_id=m.hub_id
	LEFT JOIN box_inputs i ON i.box=r.box AND i.source=r.source AND i.request_key=r.request_key
	WHERE m.device_id=? AND m.box IS NOT NULL AND `

// ReadSend returns what a device's message says now, and false if it saved none
// under the rid.
func ReadSend(ctx context.Context, db *store.Store, device, rid string) (SendState, bool, error) {
	all, err := readSends(ctx, db, sendStates+"m.rid=?", device, rid)
	if err != nil || len(all) == 0 {
		return SendState{}, false, err
	}
	return all[0], true, nil
}

// SendsSince returns the device's messages that changed after a version, in the
// order of their versions: at most limit, the last ones.
func SendsSince(ctx context.Context, db *store.Store, device string, since int64, limit int) ([]SendState, error) {
	return readSends(ctx, db, `SELECT * FROM (`+sendStates+`m.version>? ORDER BY m.version DESC LIMIT ?) ORDER BY version`, device, since, limit)
}

func readSends(ctx context.Context, db *store.Store, query string, args ...any) (all []SendState, err error) {
	rows, err := db.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s SendState
		var state, outcome string
		var said int
		var going bool
		if err := rows.Scan(&s.RID, &s.Kind, &s.Version, &s.At, &s.Reason, &state, &outcome, &said, &going); err != nil {
			return nil, err
		}
		if s.Kind == "message" {
			s.Kind = "text"
		}
		for i, name := range receipts {
			if said&(1<<i) != 0 {
				s.Receipt = append(s.Receipt, name)
			}
		}
		if s.State, s.Outcome, err = sendState(state, outcome, s.Reason, said, going); err != nil {
			return nil, err
		}
		if s.Outcome == "refused" && s.Reason == "" {
			s.Reason = "not_written"
		}
		all = append(all, s)
	}
	return all, rows.Err()
}

// sendState judges a message by its request's state (empty if it was refused at
// once), its input's outcome and what the harness said.
func sendState(state, input, reason string, said int, going bool) (string, string, error) {
	switch {
	case state == "" || state == "discarded":
		switch reason {
		case "":
			return "", "", errStale
		case "held_too_long", "queued_too_long":
			return "done", "expired", nil
		}
		return "done", "refused", nil
	case state == "held":
		return "queued", "", nil
	case input == "pending":
		return "sending", "", nil
	case input == "":
		return "", "", errStale // a write without its record
	case said&saidRefused != 0 && said&saidStarted == 0:
		return "done", "failed", nil
	case said != 0:
		return "done", "delivered", nil
	case input == "notWritten":
		return "done", "refused", nil
	case input == "unknown":
		return "done", "unknown", nil
	case going:
		return "sending", "", nil
	}
	return "done", "unconfirmed", nil
}
