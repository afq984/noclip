package boxes

// What noclip tells an agent about one that it started: that a turn ended, that
// it stopped, or that it never ran. Each is a message held for the starter's run,
// saved in the transaction that saves what it tells of. So none is sent twice,
// and none is lost unless the starter doesn't run.

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/transcript"
)

// noticeKey begins a notice's request key, which goes on with the event that the
// app gets as from.event, and with what it tells of: a run, or a place in one.
const noticeKey = "notice/"

// A run's last event if it had work. A stop first interrupts the turn, and that
// tells of it already.
const cutOff, cutOffWhat = "cut_off", "has stopped in the middle of its work"

const noticeStart = noclipTag + "Not from the user. An agent you started "

type notice struct {
	box, starter, agent, name string
	event, at                 string
	what                      string // in noclip's words
	saidIs, said              string // what the agent or its program said, and what that is
}

// aboutRun begins a notice about a run's agent. It isn't ok for the user's agents.
func aboutRun(ctx context.Context, c *sql.Conn, box, job string) (n notice, ok bool, err error) {
	n = notice{box: box, at: job}
	err = c.QueryRowContext(ctx, `SELECT s.agent,s.starter,d.name FROM box_starts s JOIN box_drivers d USING(box,agent)
		WHERE s.box=? AND s.job=? AND s.starter<>'owner'`, box, job).Scan(&n.agent, &n.starter, &n.name)
	if errors.Is(err, sql.ErrNoRows) {
		return n, false, nil
	}
	return n, err == nil, err
}

func (n notice) text() string {
	line := noticeStart + n.what + ": " + named(n.agent, n.name) + "."
	if n.said == "" {
		return line
	}
	said := n.said
	if len(said) > msgwire.MaxText {
		said = transcript.Head(said, msgwire.MaxText)
		n.saidIs += fmt.Sprintf(", the first %d of its %d bytes,", len(said), len(n.said))
	}
	return line + " " + n.saidIs + " is every line that starts with >:\n\n" + quote(said)
}

// save holds the notice for the run that the starter has now. Without one it is
// dropped. A run that takes no more input drops it with its other messages.
func (n notice) save(ctx context.Context, c *sql.Conn) error {
	w := input{State: "held", request: request{Source: noclipSource + n.agent, Key: noticeKey + n.event + "/" + n.at, Kind: "message"}}
	w.Box = n.box
	err := c.QueryRowContext(ctx, `SELECT d.job FROM box_drivers d JOIN box_starts s USING(box,job) JOIN box_instances i USING(box,instance)
		WHERE d.box=? AND d.agent=? AND d.disposition IN ('starting','live') AND i.retired_at IS NULL`, n.box, n.starter).Scan(&w.Job)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	text := n.text()
	if w.inputLine, err = claudeLine(claude.PromptLine(claude.LineID(w.Box, w.Source, w.Key), []claude.Block{{Text: text}})); err != nil {
		return err
	}
	w.LineBytes, w.digest = len(w.Body), promptDigest([]promptBlock{{Kind: "text", Data: []byte(text)}})
	return insertRequest(ctx, c, &w)
}

// noticeDue says whether a notice is due for the turn whose result is at ?4, or
// for one before it whose end wasn't told because subagents were at work. None is
// due for a turn that only the user wrote in.
const noticeDue = `SELECT EXISTS (SELECT 1 FROM box_events e LEFT JOIN box_requests r ON r.box=e.box AND r.hub_id=e.matched_hub_id
	WHERE e.box=?1 AND e.instance=?2 AND e.process=?3 AND e.stream='stdout' AND e.decision='applied' AND e.turn IS NOT NULL
	AND (e.kind IN ('turn','listed') OR e.kind='receipt' AND json_extract(CAST(e.payload AS TEXT),'$.state')='started')
	AND e.end_offset>coalesce((SELECT end_offset FROM box_events
		WHERE box=?1 AND instance=?2 AND process=?3 AND stream='stdout' AND kind='result' AND decision='applied' AND end_offset<?4
		AND (coalesce(json_extract(CAST(payload AS TEXT),'$.agents'),0)=0 OR json_extract(CAST(payload AS TEXT),'$.terminal') GLOB 'aborted*')
		ORDER BY end_offset DESC LIMIT 1),0)
	GROUP BY e.turn HAVING count(r.hub_id)=0 OR max(instr(r.source,':'))>0)`

// turnEnded tells of a turn that ended with the event e. While subagents work,
// Claude Code goes on by itself when they end, and that turn's end tells of both.
// An interrupted agent may not go on, so its starter hears at once.
func (b *decodedBatch) turnEnded(ctx context.Context, c *sql.Conn, k child, e event) error {
	if !b.started {
		return nil
	}
	var p struct {
		Error            bool
		Terminal         string
		Agents, Commands int
	}
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return err
	}
	interrupted := strings.HasPrefix(p.Terminal, "aborted")
	if p.Agents > 0 && !interrupted {
		return nil
	}
	var due, stop bool
	if err := c.QueryRowContext(ctx, noticeDue+`,EXISTS (SELECT 1 FROM box_requests WHERE box=?1 AND job=?5 AND kind='stop')`,
		k.Box, k.Instance, k.Process, e.End, k.Job).Scan(&due, &stop); err != nil {
		return err
	}
	stop = stop && interrupted
	if !due && !stop {
		return nil
	}
	n, ok, err := aboutRun(ctx, c, k.Box, k.Job)
	if err != nil || !ok {
		return err
	}
	if stop {
		n.event, n.what = cutOff, cutOffWhat
		return n.save(ctx, c)
	}
	frame := b.in.Stdout[:e.End-b.in.Checkpoint.Stdout-1]
	var said struct {
		Result string
		Errors []string
	}
	json.Unmarshal(frame[bytes.LastIndexByte(frame, '\n')+1:], &said) // the decoder has read it as JSON
	n.event, n.what, n.saidIs, n.said = "ended", "ended its turn", "Its last message", said.Result
	switch {
	case interrupted:
		n.event, n.what, n.said = "interrupted", "was interrupted", ""
	case p.Error:
		n.event, n.what, n.saidIs = "error", "ended its turn with an error", "The error"
		n.said = cmp.Or(n.said, strings.Join(said.Errors, "\n"))
	case n.said == "":
		n.what += " without a message"
	}
	if p.Commands == 1 {
		n.what += ", with 1 command still running"
	} else if p.Commands > 1 {
		n.what += fmt.Sprintf(", with %d commands still running", p.Commands)
	}
	n.at += fmt.Sprintf("/%d", e.End)
	return n.save(ctx, c)
}

// runEnded tells of a run that is about to be saved as over.
func runEnded(ctx context.Context, c *sql.Conn, k startKey) error {
	n, ok, err := aboutRun(ctx, c, k.Box, k.Job)
	if err != nil || !ok {
		return err
	}
	var told, ready, resumed, working bool
	var state []byte
	if err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_requests WHERE box=?1 AND source=?3 AND request_key=?4),
		p.startup='ready',s.operation='resume',p.adapter_state,d.turn IS NOT NULL
		FROM box_drivers d JOIN box_starts s USING(box,job) JOIN box_processes p USING(box,instance,process)
		WHERE d.box=?1 AND d.job=?2`, k.Box, k.Job, noclipSource+n.agent, noticeKey+cutOff+"/"+k.Job).
		Scan(&told, &ready, &resumed, &state, &working); err != nil || told {
		return err
	}
	var last struct{ Background claude.Background }
	json.Unmarshal(state, &last) // a damaged state counts nothing
	switch {
	case !ready:
		n.saidIs, n.said = "What it printed", lastLines(claude.Stderr(state))
		return n.didNotStart(ctx, c, "notStarted", resumed)
	case working || last.Background.Agents > 0:
		n.event, n.what = cutOff, cutOffWhat
	default:
		n.event, n.what = "stopped", "has stopped"
	}
	return n.save(ctx, c)
}

// didNotStart tells of a start that failed, or that nobody can tell of. Of a
// Resume the starter hears nothing: it knows that the agent has stopped.
func (n notice) didNotStart(ctx context.Context, c *sql.Conn, outcome string, resumed bool) error {
	if resumed {
		return nil
	}
	n.event, n.what = "failed", "didn't start"
	if outcome == "unknown" {
		n.event, n.what = "unknown", "may not have started, noclip can't tell"
	}
	return n.save(ctx, c)
}
