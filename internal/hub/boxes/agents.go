package boxes

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
)

// Agents is box's agents as the app is told them, in ID order, as far as the
// records say. Only its questions' words come from the box's output; the registry
// adds line2, which does too. since and asOf are when this hub saw the change:
// what it only found as it is has none until the registry gets it from the
// session's file (state.Recalled).
//
// told is what the app has of an agent already (state.Registry.Get). A run it has as ended is taken
// from there while the driver still says so, as only its name and whether it's removed can change
// before the next run. An agent whose records can't be read stays as told has it,
// stale unless it had ended, or is left out, and bad says which. err means that no list could be made.
func Agents(ctx context.Context, db *store.Store, box string, told func(m, term string) (hub.Agent, bool)) (out []hub.Agent, bad, err error) {
	if installed, err := hasTables(ctx, db); !installed {
		return nil, nil, err
	}
	drivers, err := boxDrivers(ctx, db, box)
	if err != nil {
		return nil, nil, err
	}
	said, bad := readSaid(ctx, db, box)
	for _, d := range drivers {
		old, had := told("box:"+box, d.agent)
		old.Elsewhere = said[d.agent].app() // the only news there can be of an ended one
		if had && d.disposition == "ended" && old.Driver.Ended() && old.Driver.Run == d.job && old.Name == d.name && old.Removed == d.removed {
			out = append(out, old)
			continue
		}
		// One query each, so that other users of the database get their turn in between.
		a, err := readAgent(ctx, db, box, d.agent)
		if err != nil {
			bad = errors.Join(bad, fmt.Errorf("agent %s: %w", d.agent, err))
			if !had {
				continue
			}
			a = old
			a.Stale = !a.Driver.Ended()
		} else if had {
			a.Since, a.AsOf = old.Since, old.AsOf
			if a.Status != old.Status || a.Turn != old.Turn || a.CompletionSeq != old.CompletionSeq {
				a.Since = time.Now().UnixMilli()
				a.AsOf = a.Since
			}
			dateQuestions(a.Questions, old.Questions)
		} else {
			for i := range a.Questions { // found as they are: when isn't known
				a.Questions[i].Since = 0
			}
		}
		a.Elsewhere = old.Elsewhere
		out = append(out, a)
	}
	return out, bad, nil
}

type boxDriver struct {
	agent, job, disposition, name string
	removed                       bool
}

// boxDrivers is which run each of box's agents has, how far it got, and what the user can change
// of one that has ended.
func boxDrivers(ctx context.Context, db *store.Store, box string) ([]boxDriver, error) {
	rows, err := db.DB.QueryContext(ctx, "SELECT d.agent,d.job,d.disposition,"+ShownName+","+isRemoved+" FROM box_drivers d WHERE d.box=? ORDER BY d.agent", box)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []boxDriver
	for rows.Next() {
		var d boxDriver
		if err := rows.Scan(&d.agent, &d.job, &d.disposition, &d.name, &d.removed); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// turnOpened is where the hub saved the opening of the turn that a driver d with
// process p has open. Codex's can open with the receipt of a prompt, and nothing that
// names it later changes that. A turn opened at reservation has no opening
// event. Its handle comes from the input allocated to the prompt.
var turnOpened string

func turnOpenedSQL() string {
	return `coalesce(CASE WHEN d.harness ` + inReceipt + ` THEN (SELECT min(t.end_offset) FROM box_events t WHERE t.box=p.box
		AND t.instance=p.instance AND t.process=p.process AND t.kind IN ('turn','receipt') AND t.turn=d.turn AND t.decision='applied')
	ELSE (SELECT max(t.end_offset) FROM box_events t WHERE t.box=p.box AND t.instance=p.instance
		AND t.process=p.process AND t.kind='turn' AND t.turn=d.turn AND t.decision='applied') END,
	(SELECT i.input_id FROM box_requests r JOIN box_inputs i USING(box,source,request_key)
		WHERE r.box=d.box AND r.job=d.job AND r.kind='message' AND r.line_id=d.turn AND i.instance=p.instance AND i.process=p.process),0)`
}

// userStopped holds where the user's Stop ended the run that driver d's row
// speaks of: the one whose turn has no result, which a Resume keeps until the
// new run is ready, or else the latest, once ended. An exit that is known says so
// after a Stop of the agent, which is saved only while no exit is: Claude Code
// then exits 0, or 1 out of a turn, or takes the signal the Stop ends with, and
// any other signal is a crash. An exit that will never be known says so if the
// user stopped the box, which ends what still ran in it.
const userStopped = `EXISTS (SELECT 1 FROM box_starts us LEFT JOIN box_processes up USING(box,instance,process)
	WHERE us.box=d.box AND us.job=CASE WHEN d.resume_turn IS NULL THEN d.job ELSE d.resume_job END
	AND (d.resume_turn IS NOT NULL OR d.disposition='ended') AND CASE WHEN up.exit_code IS NOT NULL
	THEN (up.exit_code>=0 OR up.exit_code IN (-15,-9)) AND EXISTS (SELECT 1 FROM box_requests u INDEXED BY box_request_job
		WHERE u.box=us.box AND u.job=us.job AND u.kind='stop')
	ELSE coalesce(up.exit_unknown,0) AND EXISTS (SELECT 1 FROM box_instances u
		WHERE u.box=us.box AND u.instance=us.instance AND u.retired_reason='stopped') END)`

// keptThread says that Codex has the thread of driver d with start s: it keeps none that
// never had a turn (measured). Claude Code's case is settled as it is resumed.
var keptThread string

func keptThreadSQL() string {
	return `(d.harness NOT ` + inDropsEmptySession + ` OR d.completions>0 OR d.resume_turn IS NOT NULL OR s.operation='resume')`
}

// turnHandle names a turn to the app: the hub's own handle, not the harness's ID.
func turnHandle(job string, opened int64) string { return fmt.Sprintf("t-%s-%d", job, opened) }

const pendingQuestion = `EXISTS (SELECT 1 FROM agy_questions q WHERE q.box=d.box AND q.job=d.job)`
const commandTurn = `EXISTS (SELECT 1 FROM codex_commands c WHERE c.box=d.box AND c.agent=d.agent AND c.turn=d.turn)`

func readAgentSQL() string {
	return `SELECT d.job,d.harness,d.disposition,` + ShownName + `,
		d.name,coalesce((SELECT by FROM agent_names n WHERE n.box=d.box AND n.agent=d.agent),''),coalesce(s.starter,''),coalesce(s.session,''),
		coalesce(s.folder,''),s.outcome,coalesce(p.startup,''),coalesce(p.input_state,'open'),p.exit_code IS NOT NULL,
		coalesce(p.exit_unknown,0),coalesce(p.bad_move,0),d.resume_job IS NOT NULL AND ` + keptThread + `,d.resume_turn IS NOT NULL,
		coalesce((SELECT f.code FROM box_stream_ranges f WHERE f.box=p.box AND f.instance=p.instance
			AND f.process=p.process AND f.kind='fault' ORDER BY f.code IN ('reset','session_change') DESC LIMIT 1),''),
		CASE d.disposition WHEN 'live' THEN coalesce(d.turn,'') ELSE '' END,
		` + turnOpened + `,
		EXISTS (SELECT 1 FROM box_events q INDEXED BY box_event_turn WHERE q.box=p.box AND q.instance=p.instance
			AND q.process=p.process AND q.turn=d.turn AND ` + openQuestion + `),
		` + pendingQuestion + `,
		d.completions,(SELECT home FROM boxes WHERE id=d.box),
		CASE WHEN d.disposition='ended' AND p.startup<>'ready' THEN p.adapter_state END,
		CASE WHEN d.disposition='live' AND json_valid(CAST(p.adapter_state AS TEXT))
			THEN json_extract(CAST(p.adapter_state AS TEXT),'$.background') END,
		CASE WHEN d.disposition='live' AND json_valid(CAST(p.adapter_state AS TEXT))
			THEN coalesce(json_extract(CAST(p.adapter_state AS TEXT),'$.init.mode')='plan',0) ELSE 0 END,
		CASE WHEN p.startup='ready' AND json_valid(CAST(p.adapter_state AS TEXT))
			THEN json_extract(CAST(p.adapter_state AS TEXT),'$.context') END,
		EXISTS (SELECT 1 FROM box_stream_ranges l WHERE l.box=p.box AND l.instance=p.instance
			AND l.process=p.process AND l.kind='loss' AND (l.code IN ('unused','cut') OR EXISTS (SELECT 1 FROM box_stream_ranges f
				WHERE f.box=l.box AND f.instance=l.instance AND f.process=l.process AND f.stream=l.stream AND f.kind='fault'))),
		` + userStopped + `,
		d.completions>0
			OR EXISTS (SELECT 1 FROM box_starts o WHERE o.box=d.box AND o.agent=d.agent AND o.operation='attach')
			OR EXISTS (SELECT 1 FROM box_inputs i JOIN box_requests q USING(box,source,request_key)
				JOIN box_starts o USING(box,instance,process)
				WHERE i.box=d.box AND o.agent=d.agent AND q.kind='message' AND i.outcome<>'notWritten'),coalesce(s.operation,''),
		coalesce((SELECT at FROM run_starts WHERE box=d.box AND job=d.job),0),
		coalesce((SELECT reason FROM box_stream_ranges f
			WHERE (f.box,f.instance,f.process)=(p.box,p.instance,p.process)
			AND f.kind='fault' AND f.reason GLOB 'auto:*' LIMIT 1),
			CASE WHEN p.startup IS NOT 'ready' AND d.resume_job IS NOT NULL THEN
				(SELECT f.reason FROM box_starts z JOIN box_stream_ranges f USING(box,instance,process)
				WHERE z.box=d.box AND z.job=d.resume_job AND f.kind='fault' AND f.reason GLOB 'auto:*' LIMIT 1)
			END,''),
		coalesce(lr.first_at,0),coalesce(lr.last_at,0),
		` + commandTurn + `,
		` + isRemoved + `
		FROM box_drivers d JOIN ` + starts + ` s USING(box,job)
		LEFT JOIN box_processes p USING(box,instance,process)
		LEFT JOIN login_rejections lr ON lr.box=d.box AND lr.agent=d.agent
		WHERE d.box=? AND d.agent=?`
}

func readAgent(ctx context.Context, db *store.Store, box, agent string) (hub.Agent, error) {
	var job, harness, session, starter, turn, home, started, by string
	var opened int64
	var operation string
	var note string
	var begun int64
	var saved []byte      // the decoder's state, of an attempt that ended unready
	var background []byte // and what a live one counts in the background
	var alone bool        // and that its turn is a command's
	var plans bool        // and that it is in plan mode
	var full []byte       // how full its context is, or was as it ended
	var r run
	var resume, lost, asks, stopped bool
	var asked bool // a question ended its last turn, and the next message answers it
	var told bool  // something was said in its session
	a := hub.Agent{M: "box:" + box, Term: agent, Box: &hub.BoxRef{Box: box, Agent: agent}, Status: "unknown"}
	if err := db.DB.QueryRowContext(ctx, readAgentSQL(), box, agent).Scan(&job, &harness, &r.disposition, &a.Name,
		&started, &by, &starter, &session, &a.Cwd, &r.outcome, &r.startup,
		&r.input, &r.exited, &r.exitUnknown, &r.moved, &resume, &lost, &r.fault, &turn, &opened, &asks, &asked, &a.CompletionSeq, &home, &saved, &background, &plans, &full, &r.unread, &stopped, &told, &operation, &begun, &note,
		&a.LoginRejectedSince, &a.LoginRejectedAt, &alone, &a.Removed); err != nil {
		return hub.Agent{}, err
	}
	a.Kind, a.HarnessName = harness, cmp.Or(report(harness).Name, harness)
	if by != "" {
		a.Renamed = hub.Renamed{By: by, Was: started}
	}
	a.Transcript = codecs[harness].offered // else the app shows nothing of it
	homes := []string{home}                // the box's own
	if box == launch.HostID {
		homes = homesOf(home) // a host agent's folder has its links followed
	}
	a.Cwd = homeShort(a.Cwd, homes...)
	if starter != "owner" { // else the user started it
		a.StartedBy = starter
	}
	a.Driver = &hub.Driver{Run: job, StartedAt: begun, Resume: resume && r.disposition == "ended" && startsIn(box, harness), UserStopped: stopped}
	a.Driver.State, a.Driver.Reason = r.driver()
	if note != "" {
		automaticStop(a.Driver, note)
		if a.Driver.State == "stopped" {
			a.Outcome = "unknown"
		}
	}
	// What became of its turn can't be told of an agent that is followed no
	// further: the app has it wait for the user, who can Stop it.
	switch a.Driver.Reason {
	case "output_unusable", "stalled":
		a.Outcome = "unknown"
	case "session_moved":
		if a.Driver.State != "stopped" { // one that ended can be resumed
			a.Outcome = "unknown"
		}
	}
	switch {
	case a.Driver.State != "failed" || !runs(harness):
	case r.fault == modeUnknown:
		a.Driver.Error = "A newer version of noclip set this agent’s permissions, and the version that went on with its start didn’t know them."
	default:
		c := codecs[harness]
		a.Driver.Error = lastLines(c.stderr(saved))
		if c.unready != nil {
			if why := c.unready(saved); why != "" {
				a.Driver.Error, a.Driver.Original = why, a.Driver.Error
			}
		}
	}
	// One that failed to take a session over doesn't have it: its key would
	// stand for the agent that has it now (HostConversations).
	if operation == "attach" && r.disposition == "ended" && r.startup != "ready" {
		session = ""
	}
	if told {
		a.SessionID = session
		if harness == "claude" {
			a.Session = session
		}
	}
	if session != "" {
		a.Conv = &hub.Conv{Key: harness + "/" + session, Liveness: liveness[a.Driver.State]}
	}
	if lost {
		a.Outcome = "unknown"
	}
	if asks && (r.disposition == "live" || note != "") { // a suspended agent keeps them
		var err error
		if a.Questions, a.MoreQuestions, err = readQuestions(ctx, db, box, job); err != nil {
			return hub.Agent{}, err
		}
	}
	if note != "" {
		a.Driver.ClosedQuestions, a.Questions, a.MoreQuestions = a.Questions, nil, 0
	}
	if turn != "" && a.Driver.State != "initializing" && note == "" { // which takes no Interrupt
		a.Turn, a.TurnAlone = turnHandle(job, opened), alone
	}
	if full != nil && a.Driver.Reason == "" { // a Resume goes on with the same context
		var c struct {
			hub.Context
			At int64 // Codex's: where its output said so
		}
		if err := json.Unmarshal(full, &c); err != nil {
			return hub.Agent{}, err
		}
		picked := false
		if report(harness).ModelNextTurn {
			if err := db.DB.QueryRowContext(ctx, pickedSince, box, agent, job, c.At).Scan(&picked); err != nil {
				return hub.Agent{}, err
			}
		}
		if c.Used > 0 && c.Limit > 0 && !picked {
			a.Context = &c.Context
		}
	}
	if a.Driver.State == "live" && a.Driver.Reason == "" && !lost { // else what it does can't be told
		switch {
		case asks || asked && turn == "":
			a.Status = "blocked"
		case turn != "":
			a.Status = "working"
		default:
			a.Status = "idle"
		}
		if plans {
			a.Mode = "plan"
		}
		var models AgentModels
		var err error
		if report(a.Kind).ModelNextTurn {
			models, err = records{db}.turnModels(ctx, box, agent, a.Kind)
		} else {
			models, err = readModels(ctx, db, box, job)
		}
		if err != nil {
			return hub.Agent{}, err
		}
		a.Model, a.Effort, a.NextModel = models.Name, models.Effort, models.Next
		if background != nil {
			a.Background = new(hub.BoxBackground)
			if err := json.Unmarshal(background, a.Background); err != nil {
				return hub.Agent{}, err
			}
		}
	}
	var err error
	if a.Interrupted, err = interrupted(ctx, db, box, agent); err != nil {
		return hub.Agent{}, err
	}
	return a, nil
}

// liveness is conv.liveness for each driver state (api.md §2.9).
var liveness = map[string]string{"starting": "pending", "initializing": "pending", "live": "live", "stopping": "live",
	"stopped": "exited", "failed": "exited", "unconfirmed": "stale"}

// run is what the records hold of an agent's latest attempt.
type run struct {
	disposition, outcome, startup, input, fault string
	exited, exitUnknown, moved, unread          bool // unread: output given up after a fault
}

func automaticStop(d *hub.Driver, note string) {
	parts := strings.SplitN(note, ":", 5)
	d.CutOff = parts[1]
	d.UserStopped = false
	if d.CutOff != "protocol" || len(parts) != 5 {
		return
	}
	line, err := base64.StdEncoding.DecodeString(parts[4])
	n, bad := strconv.Atoi(parts[3])
	if err != nil || bad != nil {
		return
	}
	d.BadLine = &hub.BadLine{Bytes: n, Kind: parts[2], Prefix: strings.ToValidUTF8(string(line[:min(len(line), 512)]), "�"), More: n > 512}
}

// driver is the attempt's state and reason, in api.md §2.9's words.
func (r run) driver() (state, reason string) {
	switch r.disposition {
	case "starting":
		return "starting", ""
	case "unknown":
		return "unconfirmed", "start_unconfirmed"
	case "ended":
		switch {
		case r.startup == "ready" || r.startup == "" && r.outcome == "started":
			// Resume goes on with the session it had, not one it moved to.
			switch {
			case r.moved || r.fault == "reset" || r.fault == "session_change":
				return "stopped", "session_moved"
			case r.unread && r.fault != lateCancelled: // which stops it at the end of a turn
				return "stopped", "output_lost"
			}
			return "stopped", ""
		case r.startup == "": // there was never a process
			return "failed", "start_failed"
		}
		return "failed", "init_failed"
	}
	switch {
	case r.exitUnknown:
		return "unconfirmed", "exit_unknown"
	case r.exited || r.input != "open":
		return "stopping", ""
	}
	state = "live"
	if r.startup == "waiting" {
		state = "initializing"
	}
	switch {
	case r.moved || r.fault == "reset" || r.fault == "session_change":
		reason = "session_moved"
	case r.fault == "gap":
		reason = "stalled"
	case r.fault != "":
		reason = "output_unusable"
	}
	return state, reason
}
