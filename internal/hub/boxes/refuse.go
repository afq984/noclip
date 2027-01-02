package boxes

// noclip can't pass on a request for permission yet, so it refuses each one, and
// the agent goes on. The output's permission events are what was asked, and the
// refuse requests what was answered, so a restart finds what is still owed.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// maxRefusals bounds how often a refusal that the box didn't write is sent again.
const maxRefusals = 5

// permission is a request still owed its refusal.
type permission struct {
	harness, key    string
	request, reason string
	method          string // Codex's, of the request
	tries           int    // refusals the box didn't write
}

// owedRefusal is the oldest permission request of an agent's process that no
// refusal has reached or may have reached, and that the harness hasn't withdrawn. An
// agent with faulted output takes no input, so it is owed none.
func (r records) owedRefusal(ctx context.Context, k child) (p permission, ok bool, err error) {
	if err = r.db.DB.QueryRowContext(ctx, "SELECT harness FROM box_starts WHERE box=? AND job=?", k.Box, k.Job).Scan(&p.harness); err != nil {
		return permission{}, false, err
	}
	var payload []byte
	err = r.db.DB.QueryRowContext(ctx, `WITH asked AS (SELECT question,payload,end_offset,ordinal,
			'refuse:'||?4||':'||CASE WHEN ?6 THEN end_offset ELSE question END||':' AS key FROM box_events
			WHERE box=?1 AND instance=?2 AND process=?3 AND stream='stdout' AND kind='permission' AND decision<>'refused')
		SELECT a.key,a.question,a.payload,(SELECT count(*) FROM box_requests
			WHERE box=?1 AND source='hub' AND request_key>a.key AND request_key<a.key||'~')
		FROM asked a WHERE NOT EXISTS (SELECT 1 FROM box_requests q LEFT JOIN box_inputs i USING(box,source,request_key)
			WHERE q.box=?1 AND q.source='hub' AND q.request_key>a.key AND q.request_key<a.key||'~'
			AND i.outcome IS NOT 'notWritten')
		AND (SELECT count(*) FROM box_requests
			WHERE box=?1 AND source='hub' AND request_key>a.key AND request_key<a.key||'~')<?5
		AND NOT EXISTS (SELECT 1 FROM box_events WHERE box=?1 AND instance=?2 AND process=?3
			AND kind='withdrawn' AND question=a.question)
		AND `+noFault+`
		ORDER BY a.end_offset,a.ordinal LIMIT 1`, k.Box, k.Instance, k.Process, k.Job, maxRefusals, codecs[p.harness].offsetRefusal).
		Scan(&p.key, &p.request, &payload, &p.tries)
	if errors.Is(err, sql.ErrNoRows) {
		return permission{}, false, nil
	}
	if err != nil {
		return permission{}, false, err
	}
	var said struct {
		Reason string `json:"decision_reason"`
		Method string
	}
	json.Unmarshal(payload, &said) // a damaged reason is none
	p.reason, p.method = said.Reason, said.Method
	return p, true, nil
}

// refusePermission saves and writes one refusal. The key names the request and
// the try, so a second call for the same one only finds what the first saved.
func (r *router) refusePermission(ctx context.Context, k child, p permission) error {
	w, err := refusal(k, p)
	if err != nil {
		return err
	}
	ticket := input{child: k, request: w.request, digest: w.digest}
	_, err = r.issueInput(ctx, ticket, nil, func(ctx context.Context, db records) (input, bool, error) {
		return db.recordInput(ctx, w, false)
	})
	return err
}

func refusal(k child, p permission) (input, error) {
	if p.key == "" {
		p.key = fmt.Sprintf("refuse:%s:%s:", k.Job, p.request)
	}
	q := request{Source: "hub", Key: fmt.Sprintf("%s%d", p.key, p.tries), Kind: "refuse"}
	refuse := codecs[p.harness].refuse
	if refuse == nil {
		return input{}, errStale
	}
	line, err := refuse(adapter.LineID(k.Box, q.Source, q.Key), p)
	sum := sha256.Sum256(line.Body)
	return input{child: k, request: q, inputLine: line, LineBytes: len(line.Body), digest: sum[:]}, err
}
