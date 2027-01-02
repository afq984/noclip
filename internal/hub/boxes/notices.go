package boxes

// What noclip tells an agent about one that it started: that a turn ended, that
// it stopped, or that it never ran. And about one that it wrote to: that a message
// was dropped. Each is a message held for the run of the agent that is told,
// saved in the transaction that saves what it tells of. So none is sent twice.
// One is lost if that agent doesn't run, or if it can't be saved. Ends of turns
// past the bound are only counted.

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/transcript"
)

// noticeKey begins a notice's request key, which goes on with the event that the
// app gets as from.event, and with what it tells of: a run, or a place in one.
const noticeKey = "notice/"

// A run's last event if it had work. A stop first interrupts the turn, and that
// tells of it already.
const cutOff, cutOffWhat = "cut_off", "has stopped in the middle of its work"

// How a notice begins: about an agent, or about a message to one.
const (
	noticeStart      = noclipTag + "Not from the user. An agent you started "
	undeliveredStart = noclipTag + "Not from the user. Your message to "
)

type notice struct {
	box, to, agent, name string // to is told about agent
	event, at            string
	what                 string // in noclip's words
	saidIs, said         string // what the agent or its program said, and what that is
	size                 int    // all of that in bytes, if said is only its start

	bound *loopBound // limits it, if nobody asked for the turn that it tells of
	left  int        // earlier turns whose ends that bound left out
}

// tell runs what saves a notice, if one is due, in the transaction that saves what
// it would tell of. That is worth more than the notice: a notice that can't be
// saved is given up, and the rest goes on.
func tell(ctx context.Context, c *sql.Conn, k startKey, save func() error) error {
	if _, err := c.ExecContext(ctx, "SAVEPOINT notice"); err != nil {
		return err
	}
	if failed := save(); failed != nil {
		// If the transaction is gone too, so is the savepoint, and all of it fails.
		if _, err := c.ExecContext(ctx, "ROLLBACK TO notice"); err != nil {
			return errors.Join(failed, err)
		}
		log.Printf("box %s: run %s: a notice about it is lost: %v", k.Box, k.Job, failed)
	}
	_, err := c.ExecContext(ctx, "RELEASE notice")
	return err
}

// aboutRun begins a notice about a run's agent. It isn't ok for the user's agents.
func aboutRun(ctx context.Context, c *sql.Conn, box, job string) (n notice, ok bool, err error) {
	n = notice{box: box, at: job}
	err = c.QueryRowContext(ctx, `SELECT s.agent,s.starter,`+ShownName+` FROM `+starts+` s JOIN box_drivers d USING(box,agent)
		WHERE s.box=? AND s.job=? AND s.starter<>'owner'`, box, job).Scan(&n.agent, &n.to, &n.name)
	if errors.Is(err, sql.ErrNoRows) {
		return n, false, nil
	}
	return n, err == nil, err
}

// Why a message wasn't delivered.
const (
	takesNoMore = "that agent takes no more messages"
	notWritten  = "noclip couldn't write it to that agent"
)

// undeliveredText is how much of a message its sender is reminded of.
const undeliveredText = 512

// undelivered tells the agent that sent a message that it's about to be discarded,
// in the transaction that does it. A starter whose agent didn't start hears that
// instead.
func undelivered(ctx context.Context, c *sql.Conn, box string, hubID uint64, why string) error {
	var k startKey
	k.Box = box
	n := notice{box: box, event: "undelivered", at: fmt.Sprint(hubID)}
	var line inputLine
	err := c.QueryRowContext(ctx, `SELECT s.job,substr(r.source,length(?3)+1),r.body,r.line_version,s.agent,`+ShownName+`
		FROM box_requests r JOIN `+starts+` s USING(box,job) JOIN box_drivers d ON d.box=s.box AND d.agent=s.agent
		LEFT JOIN box_processes p ON p.box=s.box AND p.instance=s.instance AND p.process=s.process
		WHERE r.box=?1 AND r.hub_id=?2 AND r.kind='message' AND substr(r.source,1,length(?3))=?3
		AND NOT (s.operation<>'resume' AND s.starter=substr(r.source,length(?3)+1) AND coalesce(p.startup,'')<>'ready')`,
		box, hubID, agentSource).Scan(&k.Job, &n.to, &line.Body, &line.LineVersion, &n.agent, &n.name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	return tell(ctx, c, k, func() error {
		said, ok := underHeading(line.heldText(), n.to)
		if !ok {
			return errStale
		}
		n.what, n.said = why, transcript.Head(said, undeliveredText)
		return n.save(ctx, c)
	})
}

func (n notice) text() string {
	if n.event == "undelivered" {
		return undeliveredStart + named(n.agent, n.name) + ", wasn't delivered: " + n.what +
			". It begins with every line that starts with >:\n\n" + quote(n.said)
	}
	line := noticeStart + n.what + ": " + named(n.agent, n.name) + "."
	if n.left > 0 {
		line += fmt.Sprintf(" %d more of its turns ended since the last notice: noclip tells of %d an hour that nobody asked for.", n.left, hourly)
	}
	if n.said == "" {
		return line
	}
	said := transcript.Head(n.said, msgwire.MaxPreview)
	if size := max(n.size, len(n.said)); len(said) < size {
		n.saidIs += fmt.Sprintf(", the first %d of its %d bytes,", len(said), size)
	}
	return line + " " + n.saidIs + " is every line that starts with >:\n\n" + quote(said)
}

// save holds the notice for the run that its reader has now, unless that was done
// already. Without a run it is dropped. A run that takes no more input drops it with
// its other messages.
func (n notice) save(ctx context.Context, c *sql.Conn) error {
	w := input{State: "held", request: request{Source: noclipSource + n.agent, Key: noticeKey + n.event + "/" + n.at, Kind: "message"}}
	w.Box = n.box
	var harness string
	var told bool
	err := c.QueryRowContext(ctx, `SELECT d.job,s.harness,EXISTS (SELECT 1 FROM box_requests WHERE box=?1 AND source=?3 AND request_key=?4)
		FROM box_drivers d JOIN box_starts s USING(box,job) JOIN box_instances i USING(box,instance)
		WHERE d.box=?1 AND d.agent=?2 AND d.disposition IN ('starting','live') AND i.retired_at IS NULL`,
		n.box, n.to, w.Source, w.Key).Scan(&w.Job, &harness, &told)
	if errors.Is(err, sql.ErrNoRows) || err == nil && told {
		return nil
	} else if err != nil {
		return err
	}
	if n.bound != nil {
		about := n.box + "/" + n.agent
		ok, first, _ := n.bound.take("turns "+about, n.at, about, n.box+"/"+n.to)
		if first {
			log.Printf("box %s: agent %s reached the bound of %d an hour: ends of turns that nobody asked for", n.box, n.agent, hourly)
		}
		if !ok {
			return leaveOut(ctx, c, w)
		}
	}
	err = c.QueryRowContext(ctx, `DELETE FROM box_requests WHERE box=? AND source=? AND request_key=? RETURNING CAST(body AS INTEGER)`,
		w.Box, w.Source, leftKey).Scan(&n.left)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	text := n.text()
	if w.inputLine, err = heldLine(harness, adapter.LineID(w.Box, w.Source, w.Key), text); err != nil {
		return err
	}
	w.LineBytes, w.digest = len(w.Body), promptDigest([]promptBlock{{Kind: "text", Data: []byte(text)}})
	return insertRequest(ctx, c, &w)
}

// leftKey is the request key of a record that only counts, for the next notice about
// the same agent, the turns whose ends were left out.
// It was never a message and has no line ID (NULL), so a query over all of a box's
// requests must leave it out.
const leftKey = noticeKey + "left"

func leaveOut(ctx context.Context, c *sql.Conn, w input) error {
	done, err := c.ExecContext(ctx, `UPDATE box_requests SET body=CAST(CAST(body AS INTEGER)+1 AS BLOB) WHERE box=? AND source=? AND request_key=?`, w.Box, w.Source, leftKey)
	if err != nil {
		return err
	}
	if n, err := done.RowsAffected(); err != nil || n > 0 {
		return err
	}
	w.Key, w.State, w.Body, w.digest = leftKey, "discarded", []byte("1"), promptDigest(nil)
	return insertRequest(ctx, c, &w)
}

// turnMessage places a matched message in a turn for both notices and wait.
const turnMessage = `e.kind='listed' OR e.kind='result' AND e.matched_hub_id IS NOT NULL
 OR e.kind='receipt' AND json_extract(CAST(e.payload AS TEXT),'$.state')='started'`

// noticeDue says whether a notice is due for the turn whose result is at ?4, or
// for one before it whose end wasn't told because subagents were at work, or that
// ended with a question, which this one's message answers, and
// whether the user or an agent wrote in any of them. None is due for a turn that
// only the user wrote in.
const noticeDue = `SELECT coalesce(max(due),0),coalesce(max(asked),0) FROM (
	SELECT count(r.hub_id)=0 OR max(instr(r.source,':'))>0 AS due,max(r.source NOT GLOB 'noclip:*') AS asked
	FROM box_events e LEFT JOIN box_requests r ON r.box=e.box AND r.hub_id=e.matched_hub_id
	WHERE e.box=?1 AND e.instance=?2 AND e.process=?3 AND e.stream='stdout' AND ` + acceptedEvent + ` AND e.turn IS NOT NULL
	AND (e.kind='turn' OR ` + turnMessage + `)
	AND e.end_offset>` + lastBound + `
	GROUP BY e.turn)`

// lastBound is where the turns that haven't been told of begin, before the
// result at ?4.
const lastBound = `coalesce((SELECT end_offset FROM box_events
		WHERE box=?1 AND instance=?2 AND process=?3 AND stream='stdout' AND kind='result' AND decision='applied' AND end_offset<?4
		AND (coalesce(json_extract(CAST(payload AS TEXT),'$.agents'),0)=0 OR json_extract(CAST(payload AS TEXT),'$.terminal') GLOB 'aborted*')
		AND json_extract(CAST(payload AS TEXT),'$.question') IS NULL
		ORDER BY end_offset DESC LIMIT 1),0)`

type turnResult struct {
	superseded       bool
	Error            any    // Claude Code's says whether there was one, the others' which
	Question         string // Antigravity's, which ended the turn
	Empty            bool
	Terminal, Status string // Claude Code's, the others'
	Agents, Commands int
}

// outcome is shared by notices and wait. A result with subagents still
// working defers the outcome to the following result in the same process.
func (p turnResult) outcome() string {
	switch {
	case strings.HasPrefix(p.Terminal, "aborted") || p.Status == "interrupted":
		return "interrupted"
	case p.superseded || p.Agents > 0:
		return "running"
	case p.Error == true || p.Status == "failed":
		return "error"
	case p.Question != "":
		return "question"
	default:
		return "completed"
	}
}

// turnEnded tells of a turn that ended with the event e. While subagents work,
// Claude Code goes on by itself when they end, and that turn's end tells of both.
// An interrupted agent may not go on, so its starter hears at once.
func (b *decodedBatch) turnEnded(ctx context.Context, c *sql.Conn, k child, e event) error {
	var p turnResult
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return err
	}
	outcome := p.outcome()
	if outcome == "running" {
		return nil
	}
	var due, asked, stop bool
	// A turn without work has nothing to tell of by itself, only of an earlier
	// one that waited for it.
	if p.Empty {
		var waiting bool
		if err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_events WHERE box=?1 AND instance=?2 AND process=?3
			AND stream='stdout' AND kind='result' AND decision='applied' AND end_offset<?4
			AND json_extract(CAST(payload AS TEXT),'$.empty') IS NULL AND end_offset>`+lastBound+`)`,
			k.Box, k.Instance, k.Process, e.End).Scan(&waiting); err != nil || !waiting {
			return err
		}
	}
	if err := c.QueryRowContext(ctx, noticeDue, k.Box, k.Instance, k.Process, e.End).Scan(&due, &asked); err != nil {
		return err
	}
	if outcome == "interrupted" {
		if err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_requests WHERE box=? AND job=? AND kind='stop')`,
			k.Box, k.Job).Scan(&stop); err != nil {
			return err
		}
	}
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
	why, _ := p.Error.(string)
	switch {
	case outcome == "interrupted":
		n.event, n.what, n.said = "interrupted", "was interrupted", ""
	case outcome == "error":
		n.event, n.what, n.saidIs = "error", "ended its turn with an error", "The error"
		n.said = cmp.Or(n.said, strings.Join(said.Errors, "\n"), why)
	case b.said[e.End].Bytes > 0:
		n.said, n.size = b.said[e.End].Text, b.said[e.End].Bytes
	case n.said == "" && p.Status == "": // of a Codex turn an older hub may have read the message, and not kept it
		n.what += " without a message"
	}
	if outcome == "question" {
		n.what, n.saidIs = "ended its turn with a question, which your next message to it answers", "The question"
	}
	if p.Commands == 1 {
		n.what += ", with 1 command still running"
	} else if p.Commands > 1 {
		n.what += fmt.Sprintf(", with %d commands still running", p.Commands)
	}
	n.at += fmt.Sprintf("/%d", e.End)
	if !asked {
		n.bound = b.unasked
	}
	return n.save(ctx, c)
}

// runEnded tells of a run that is about to be saved as over.
func runEnded(ctx context.Context, c *sql.Conn, k startKey) error {
	n, ok, err := aboutRun(ctx, c, k.Box, k.Job)
	if err != nil || !ok {
		return err
	}
	var told, ready, resumed, working bool
	var harness string
	var state []byte
	if err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_requests WHERE box=?1 AND source=?3 AND request_key=?4),
		p.startup='ready',s.operation='resume',s.harness,p.adapter_state,d.turn IS NOT NULL OR EXISTS (
            SELECT 1 FROM box_stream_ranges f WHERE (f.box,f.instance,f.process)=(p.box,p.instance,p.process)
            AND f.kind='fault' AND f.reason GLOB 'auto:*')
		FROM box_drivers d JOIN `+starts+` s USING(box,job) JOIN box_processes p USING(box,instance,process)
		WHERE d.box=?1 AND d.job=?2`, k.Box, k.Job, noclipSource+n.agent, noticeKey+cutOff+"/"+k.Job).
		Scan(&told, &ready, &resumed, &harness, &state, &working); err != nil || told {
		return err
	}
	var last struct{ Background struct{ Agents int } }
	json.Unmarshal(state, &last) // a damaged state counts nothing
	switch {
	case !ready:
		n.saidIs, n.said = "What it printed", lastLines(codecs[harness].stderr(state))
		return n.didNotStart(ctx, c, "notStarted", resumed)
	case working || last.Background.Agents > 0:
		n.event, n.what = cutOff, cutOffWhat
	default:
		n.event, n.what = "stopped", "has stopped"
	}
	return n.save(ctx, c)
}

// startFailed tells of a start that never got a process.
func startFailed(ctx context.Context, c *sql.Conn, k startKey, outcome string, resumed bool) error {
	n, ok, err := aboutRun(ctx, c, k.Box, k.Job)
	if err != nil || !ok {
		return err
	}
	return n.didNotStart(ctx, c, outcome, resumed)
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
