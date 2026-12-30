package boxes

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/transcript"
)

// An empty request field means omitted. An explicit default has a name.
type startChoices struct {
	Folder, Mode, Model, Effort string
}

// Compare only the original request on retry. Source comes from the
// authenticated requester. Never save commands, prompts or login contents.
type startIntent struct {
	Source, Key, Kind         string
	Agent, Harness            string
	RequestedSession, TaskRef string
	Operation                 string
	Requested                 startChoices
	Name                      string // the starter's label for a new agent, or empty
	AcceptIncompleteScan      bool
	// On Resume the latest attempt may have failed before readiness.
	ExpectedJob           string
	OriginJob, OriginTurn string
	Message               string // a digest of the first message, or ""
}

func (i startIntent) valid() bool {
	if i.Source == "" || i.Key == "" || i.Kind == "" {
		return false
	}
	if i.Operation != "resume" && (i.ExpectedJob != "" || i.OriginJob != "" || i.OriginTurn != "") {
		return false
	}
	if i.Message != "" && (i.Operation != "create" || !runs(i.Harness)) {
		return false
	}
	// Not only the app's API starts agents, so the name is checked here too.
	if i.Name != "" && (i.Kind != "agent" || i.Operation == "resume" || !agentwire.ValidName(i.Name)) {
		return false
	}
	if i.Kind == "agent" && !addressable(i.Agent) {
		return false
	}
	if i.Kind == "agent" && runs(i.Harness) {
		if i.AcceptIncompleteScan && i.Harness != "claude" { // whose sessions no other harness's scan is for
			return false
		}
		switch i.Operation {
		case "create":
			return i.RequestedSession == ""
		case "attach":
			return i.RequestedSession != ""
		case "resume":
			return i.RequestedSession != "" && i.ExpectedJob != "" && i.OriginJob != "" && i.Requested == (startChoices{})
		default:
			return false
		}
	}
	if i.Operation != "" || i.Requested != (startChoices{}) || i.AcceptIncompleteScan {
		return false
	}
	if i.Kind == "agent" {
		return i.Harness != ""
	}
	return i.Agent == "" && i.RequestedSession == "" && (i.Kind != "login" || i.Harness != "")
}

type startKey struct {
	Box, Job string
	client.Pending
}

type start struct {
	startKey
	startIntent
	// Only a fresh proposal needs resolution. Create gets its session
	// here after the key lookup. Attach and Resume name it in the request.
	Session, Starter, SnapshotPolicy string
	Resolved                         startChoices
	StockVersion                     int64
	First                            StartMessage // saved with a new start, as a held message
	files                            *Attachments // takes First's files
	asked                            *asked       // an agent's start: its run is checked again as the start is saved
	unsaved                          bool         // a Resume of a session with nothing saved; only the command shows it
	model, effort                    string       // what the user chose since the agent began; only the command shows them
	Revision                         int64
	Outcome                          string // empty only for an unsaved proposal
	Process                          int
	mounts                           string // the box's bind mounts, for the start-up text
}

// runs says whether the hub can run agents of a harness. In SQL that is inRuns.
func runs(harness string) bool { _, ok := codecs[harness]; return ok }

const inRuns = `IN ('claude','codex','agy')`

// starts is box_starts with all that is saved of a start. A part of it is in
// agent_starts for a harness other than Claude Code, so read these columns here.
const starts = `(SELECT s.box,s.job,s.instance,s.start_id,s.kind,s.source,s.request_key,s.agent,s.harness,s.revision,
	s.session,s.task_ref,s.message,s.requested_name,s.outcome,s.process,s.snapshot_policy,s.accept_incomplete_scan,
	coalesce(s.operation,a.operation) AS operation,coalesce(s.requested_folder,a.requested_folder) AS requested_folder,
	coalesce(s.requested_mode,a.requested_mode) AS requested_mode,coalesce(s.requested_model,a.requested_model) AS requested_model,
	coalesce(s.folder,a.folder) AS folder,coalesce(s.mode,a.mode) AS mode,coalesce(s.model,a.model) AS model,
	coalesce(s.starter,a.starter) AS starter,coalesce(s.stock_version,a.stock_version) AS stock_version,
	coalesce(s.expected_job,a.expected_job) AS expected_job,coalesce(s.origin_job,a.origin_job) AS origin_job,
	coalesce(s.origin_turn,a.origin_turn) AS origin_turn
	FROM box_starts s LEFT JOIN agent_starts a USING(box,job))`

const selectStart = `SELECT box,job,instance,start_id,source,request_key,kind,coalesce(agent,''),harness,
	coalesce(session,''),coalesce(task_ref,''),revision,outcome,coalesce(process,0),
	coalesce(operation,''),coalesce(requested_folder,''),coalesce(requested_mode,''),coalesce(requested_model,''),
	coalesce(folder,''),coalesce(mode,''),coalesce(model,''),coalesce(starter,''),
	coalesce(stock_version,0),coalesce(snapshot_policy,''),coalesce(accept_incomplete_scan,0),
	coalesce(expected_job,''),coalesce(origin_job,''),coalesce(origin_turn,''),coalesce(message,''),coalesce(requested_name,''),
	coalesce((SELECT value FROM agent_choices c WHERE operation<>'resume'
		AND (c.box,c.agent,c.kind,c.request)=(o.box,o.agent,'effort',0)),''),
	coalesce((SELECT before FROM agent_moves m WHERE (m.box,m.job)=(o.box,o.job) ORDER BY n LIMIT 1),session,'') FROM ` + starts + ` o`

func scanStart(row *sql.Row) (start, error) {
	var s start
	err := row.Scan(&s.Box, &s.Job, &s.Instance, &s.ID, &s.Source, &s.Key, &s.Kind, &s.Agent,
		&s.Harness, &s.Session, &s.TaskRef, &s.Revision, &s.Outcome, &s.Process,
		&s.Operation, &s.Requested.Folder, &s.Requested.Mode, &s.Requested.Model,
		&s.Resolved.Folder, &s.Resolved.Mode, &s.Resolved.Model, &s.Starter,
		&s.StockVersion, &s.SnapshotPolicy, &s.AcceptIncompleteScan, &s.ExpectedJob, &s.OriginJob, &s.OriginTurn,
		&s.Message, &s.Name, &s.Requested.Effort, &s.RequestedSession)
	if s.Operation == "create" {
		s.RequestedSession = ""
	}
	return s, err
}

const runningInstance = `box=?1 AND instance=?2 AND retired_at IS NULL AND EXISTS
	(SELECT 1 FROM boxes WHERE id=?1 AND phase='running' AND launch_revision=box_instances.revision)`

func (r records) savedStart(ctx context.Context, id string, intent startIntent) (start, error) {
	if !intent.valid() {
		return start{}, errors.New("invalid box start")
	}
	s, err := scanStart(r.db.DB.QueryRowContext(ctx, selectStart+`
		WHERE box=? AND source=? AND request_key=?`, id, intent.Source, intent.Key))
	if err == nil && s.startIntent != intent {
		return start{}, errors.New("box start request changed")
	}
	return s, err
}

// planStart returns the original operation on retry, even across replacement.
// Only a new proposal goes to Start. Its ID is spent only when saveStart commits.
func (r records) planStart(ctx context.Context, b box, intent startIntent) (start, error) {
	s, err := r.savedStart(ctx, b.ID, intent)
	if !errors.Is(err, sql.ErrNoRows) {
		return s, err
	}
	var last, revision int64
	err = r.db.DB.QueryRowContext(ctx, `SELECT last_start_id,revision FROM box_instances WHERE `+runningInstance+`
		AND NOT EXISTS (SELECT 1 FROM box_starts WHERE box=?1 AND instance=?2 AND outcome='pending')`,
		b.ID, b.Instance).Scan(&last, &revision)
	if err != nil {
		return start{}, err
	}
	if last == math.MaxInt64 {
		return start{}, errors.New("box start IDs exhausted")
	}
	s = start{
		startKey:    startKey{b.ID, hub.ID("j-", 16), client.Pending{Instance: b.Instance, ID: uint64(last + 1)}},
		startIntent: intent, Session: intent.RequestedSession, Revision: revision,
	}
	if s.Operation == "resume" {
		// Prepare the launch from the original job. Only the driver check
		// at save can authorize using this target.
		origin, err := scanStart(r.db.DB.QueryRowContext(ctx, selectStart+`
			WHERE box=? AND job=? AND agent=? AND harness=? AND session=? AND outcome='started'`,
			s.Box, s.OriginJob, s.Agent, s.Harness, s.Session))
		if err != nil {
			return start{}, err
		}
		s.Starter, s.StockVersion, s.SnapshotPolicy = origin.Starter, origin.StockVersion, origin.SnapshotPolicy
		s.Resolved = origin.Resolved
	}
	return s, nil
}

func (r records) pendingStart(ctx context.Context, b box) (start, error) {
	return scanStart(r.db.DB.QueryRowContext(ctx, selectStart+`
		WHERE box=?1 AND instance=?2 AND outcome='pending' AND EXISTS
		(SELECT 1 FROM box_instances WHERE box=?1 AND instance=?2 AND retired_at IS NULL)`, b.ID, b.Instance))
}

// A stale or ignored write must abort the whole transaction.
func changeOne(ctx context.Context, c *sql.Conn, query string, args ...any) error {
	return changeRows(ctx, c, 1, query, args...)
}

func changeRows(ctx context.Context, c *sql.Conn, want int64, query string, args ...any) error {
	result, err := c.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != want {
		return errStale
	}
	return err
}

var errStartCommit = errors.New("box start reservation commit failed")

// Called in the client's save callback. Recheck both the handshake and the
// allocation under the write lock. The pending index covers helpers too.
func (r records) saveStart(ctx context.Context, s start, p client.Pending) error {
	if s.Outcome != "" || s.Job == "" || !s.startIntent.valid() || p != s.Pending || p.ID == 0 || p.ID > math.MaxInt64 {
		return errStale
	}
	if s.Operation != "create" && s.Session != s.RequestedSession {
		return errStale
	}
	// The first message goes in as any other, under the app's rid and for this run.
	first := boxSend{Device: s.Source, RID: s.First.RID, Box: s.Box, Agent: s.Agent, Kind: "text", Run: s.Job, Text: s.First.Text,
		Blocks: s.First.blocks()}
	var line inputLine
	if s.Message != s.First.digest() {
		return errStale
	}
	ids, withFiles := attached(first.Blocks)
	if withFiles && s.files == nil {
		return errStale
	}
	if s.Message != "" && !withFiles {
		var err error
		said := first
		if s.asked != nil {
			first.sum, said.Text = s.asked.sum, s.asked.heading+quote(first.Text)
		}
		if line, err = said.lineFor(s.Harness); err != nil {
			return err
		}
	}
	var committing bool
	err := r.db.Tx(ctx, func(c *sql.Conn) error {
		if s.asked != nil {
			if err := callerRuns(ctx, c, s.asked.AgentRequest); err != nil {
				return err
			}
		}
		if err := changeOne(ctx, c, `UPDATE box_instances SET last_start_id=?3 WHERE `+runningInstance+`
			AND last_start_id=?3-1 AND revision=?4`, s.Box, s.Instance, s.ID, s.Revision); err != nil {
			return err
		}
		row := s
		if s.Operation != "" && s.Harness != "claude" {
			row = s.withoutDetails()
		}
		if err := changeOne(ctx, c, `INSERT INTO box_starts
			(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,session,task_ref,
			 operation,requested_folder,requested_mode,requested_model,folder,mode,model,
			 starter,stock_version,snapshot_policy,accept_incomplete_scan,expected_job,origin_job,origin_turn,message,requested_name)
			VALUES(?,?,?,?,?,?,?,nullif(?,''),?,?,nullif(?,''),nullif(?,''),
			 nullif(?,''),nullif(?,''),nullif(?,''),nullif(?,''),nullif(?,''),nullif(?,''),nullif(?,''),
			 nullif(?,''),nullif(?,0),nullif(?,''),?,nullif(?,''),nullif(?,''),nullif(?,''),nullif(?,''),nullif(?,''))`,
			s.Box, s.Instance, s.ID, s.Job, s.Kind, s.Source, s.Key, s.Agent, s.Harness, s.Revision, s.Session, s.TaskRef,
			row.Operation, row.Requested.Folder, row.Requested.Mode, row.Requested.Model, row.Resolved.Folder, row.Resolved.Mode, row.Resolved.Model,
			row.Starter, row.StockVersion, row.SnapshotPolicy, sql.NullBool{Bool: row.AcceptIncompleteScan, Valid: row.Operation != ""},
			row.ExpectedJob, row.OriginJob, row.OriginTurn, s.Message, s.Name); err != nil {
			return err
		}
		if row.Operation != s.Operation {
			if err := saveDetails(ctx, c, s); err != nil {
				return err
			}
		}
		if s.Kind == "agent" {
			if err := reserveDriver(ctx, c, s); err != nil {
				return err
			}
			if _, err := c.ExecContext(ctx, "INSERT INTO run_starts(box,job,at) VALUES(?,?,?)",
				s.Box, s.Job, time.Now().UnixMilli()); err != nil {
				return err
			}
			if err := chooseFirst(ctx, c, s); err != nil {
				return err
			}
		}
		if s.Message != "" {
			var files []transcript.File
			if withFiles {
				var reason string
				var err error
				if files, reason, err = s.files.take(ctx, c, s.Source, ids); err != nil {
					return err
				} else if reason != "" {
					return Refusal(reason) // and nothing of the start is saved
				}
				noted := first
				noted.Text = s.files.note(first.Text, files)
				if line, err = noted.lineFor(s.Harness); err != nil {
					return err
				}
			}
			if err := saveFirst(ctx, c, first, child{startKey: s.startKey}, line); err != nil {
				return err
			}
			if err := saveFiles(ctx, c, s.Box, s.Source, first.request().Key, files); err != nil {
				return err
			}
		}
		committing = true
		return nil
	})
	if err != nil && committing {
		return errors.Join(errStartCommit, err)
	}
	return err
}

// withoutDetails is the start as box_starts takes it for a harness other than
// Claude Code. saveDetails saves the rest.
func (s start) withoutDetails() start {
	s.Operation, s.Requested, s.Resolved, s.AcceptIncompleteScan = "", startChoices{}, startChoices{}, false
	s.Starter, s.StockVersion, s.SnapshotPolicy = "", 0, ""
	s.ExpectedJob, s.OriginJob, s.OriginTurn = "", "", ""
	return s
}

func saveDetails(ctx context.Context, c *sql.Conn, s start) error {
	return changeOne(ctx, c, `INSERT INTO agent_starts(box,job,operation,requested_folder,requested_mode,requested_model,
			folder,mode,model,starter,stock_version,expected_job,origin_job,origin_turn)
		VALUES(?,?,?,nullif(?,''),nullif(?,''),nullif(?,''),?,?,?,?,?,nullif(?,''),nullif(?,''),nullif(?,''))`,
		s.Box, s.Job, s.Operation, s.Requested.Folder, s.Requested.Mode, s.Requested.Model,
		s.Resolved.Folder, s.Resolved.Mode, s.Resolved.Model, s.Starter, s.StockVersion, s.ExpectedJob, s.OriginJob, s.OriginTurn)
}

// saveFirst saves a new start's message as admission saves a held one. A rid
// the device has used is another message's, and nothing is saved.
func saveFirst(ctx context.Context, c *sql.Conn, s boxSend, k child, line inputLine) error {
	if !fromAgent(s.Device) {
		if err := paired(ctx, c, s.Device); err != nil {
			return err
		}
	}
	_, used, err := savedSend(ctx, c, s)
	if used || errors.Is(err, sendError("rid_conflict")) {
		return ErrKeyReused
	}
	if err != nil {
		return err
	}
	_, err = saveSend(ctx, c, s, k, "", line)
	return err
}

var errAgentSpent = errors.New("agent name already used in this box")
var errSessionMove = errors.New("a driver in this box may have moved to another session")

func reserveDriver(ctx context.Context, c *sql.Conn, s start) error {
	// A suspended CLI may still run on a session its claim doesn't cover.
	// A registry scan can predate the fault. Check again under the write lock.
	if s.Operation == "attach" || s.Operation == "resume" {
		var blocked bool
		// A later reset can follow a different first fault on this stream.
		if err := c.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM box_drivers d JOIN box_starts s USING(box,job)
			JOIN box_stream_ranges f USING(box,instance,process) JOIN box_processes p USING(box,instance,process)
			WHERE d.box=? AND d.harness=? AND d.disposition<>'ended' AND f.kind='fault'
			AND (p.bad_move OR f.code IN ('reset','session_change') OR EXISTS (
				SELECT 1 FROM box_events e WHERE e.box=s.box AND e.instance=s.instance AND e.process=s.process
				AND e.stream='stdout' AND e.decision='refused'
				AND (e.kind='reset' OR (e.kind='session' AND e.correlation IS NOT s.session)))))`, s.Box, s.Harness).Scan(&blocked); err != nil {
			return err
		}
		if blocked {
			return errSessionMove
		}
	}
	if s.Operation == "resume" {
		return replaceDriver(ctx, c, s.startKey)
	}
	// An agent ID is spent at reservation, even if the start fails.
	var spent bool
	if err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM box_drivers WHERE box=? AND agent=?)`,
		s.Box, s.Agent).Scan(&spent); err != nil {
		return err
	}
	if spent {
		return errAgentSpent
	}
	return changeOne(ctx, c, `INSERT INTO box_drivers(box,agent,job,harness,name,session,disposition)
		SELECT box,agent,job,harness,coalesce(requested_name,''),session,'starting' FROM `+starts+`
		WHERE box=? AND job=? AND operation IS NOT 'resume'`,
		s.Box, s.Job)
}

// A failed attempt changes the latest job but leaves the target intact.
// Compare both against the saved request. A NULL origin turn means idle.
func replaceDriver(ctx context.Context, c *sql.Conn, k startKey) error {
	return changeOne(ctx, c, `UPDATE box_drivers AS d SET job=n.job,turn=NULL,disposition='starting'
		FROM `+starts+` AS n
		JOIN box_starts AS prev USING(box,agent,harness,session)
		JOIN `+starts+` AS origin USING(box,agent,harness,session)
		WHERE n.box=? AND n.job=? AND n.operation='resume'
		AND prev.job=n.expected_job AND origin.job=n.origin_job AND origin.outcome='started'
		AND (origin.starter,origin.stock_version,origin.snapshot_policy,origin.folder,origin.mode,origin.model)
		  IS (n.starter,n.stock_version,n.snapshot_policy,n.folder,n.mode,n.model)
		AND d.box=n.box AND d.agent=n.agent AND d.harness=n.harness AND d.session=n.session
		AND d.disposition='ended' AND d.job=n.expected_job
		AND d.resume_job=n.origin_job AND d.resume_turn IS n.origin_turn`, k.Box, k.Job)
}

// Only a definitive start or query result settles the slot. An unknown
// outcome still reserves the agent and any known session.
func (r records) settleStart(ctx context.Context, k startKey, outcome string, process int) error {
	var disposition string
	switch outcome {
	case "started":
		disposition = "live"
	case "notStarted":
		disposition = "ended"
	case "unknown":
		disposition = "unknown"
	default:
		return errStale
	}
	if process < 0 || (process > 0) != (outcome == "started") {
		return errStale
	}
	return r.db.Tx(ctx, func(c *sql.Conn) error {
		var agent, harness, operation string
		err := c.QueryRowContext(ctx, `UPDATE box_starts SET outcome=?5,process=nullif(?6,0)
			WHERE box=?1 AND instance=?2 AND start_id=?3 AND job=?4 AND outcome='pending'
			AND EXISTS (SELECT 1 FROM box_instances WHERE box=?1 AND instance=?2 AND retired_at IS NULL)
			RETURNING coalesce(agent,''),harness,coalesce((SELECT operation FROM `+starts+` WHERE box=?1 AND job=?4),'')`, k.Box, k.Instance, k.ID, k.Job, outcome, process).Scan(&agent, &harness, &operation)
		if err != nil {
			return err
		}
		if process != 0 {
			if err := changeOne(ctx, c, `INSERT INTO box_processes(box,instance,process,startup)
				VALUES(?,?,?,CASE WHEN ? THEN 'waiting' END)`,
				k.Box, k.Instance, process, agent != "" && runs(harness)); err != nil {
				return err
			}
		}
		if agent == "" {
			return nil
		}
		if process != 0 && operation == "resume" {
			if _, err := c.ExecContext(ctx, keptSends, k.Box, agent, k.Job); err != nil {
				return err
			}
		}
		if process == 0 {
			if err := endSends(ctx, c, k.Box, k.Instance, k.Job); err != nil {
				return err
			}
			if err := tell(ctx, c, k, func() error { return startFailed(ctx, c, k, outcome, operation == "resume") }); err != nil {
				return err
			}
		}
		return changeOne(ctx, c, `UPDATE box_drivers SET disposition=?
			WHERE box=? AND agent=? AND job=? AND harness=? AND disposition='starting'`,
			disposition, k.Box, agent, k.Job, harness)
	})
}

type driver struct {
	startKey
	Agent, Harness, Session, Turn, Disposition string
	ResumeJob, ResumeTurn                      string
	Process                                    int
}

// Keep the latest attempt and Resume target even after retirement.
func (r records) loadDriver(ctx context.Context, boxID, agent string) (driver, error) {
	var d driver
	err := r.db.DB.QueryRowContext(ctx, `SELECT d.box,d.job,s.instance,s.start_id,d.agent,d.harness,
		coalesce(d.session,''),coalesce(d.turn,''),d.disposition,coalesce(s.process,0),
		coalesce(d.resume_job,''),coalesce(d.resume_turn,'')
		FROM box_drivers d JOIN box_starts s USING(box,job,agent,harness)
		WHERE d.box=? AND d.agent=?`, boxID, agent).Scan(&d.Box, &d.Job, &d.Instance, &d.ID, &d.Agent,
		&d.Harness, &d.Session, &d.Turn, &d.Disposition, &d.Process, &d.ResumeJob, &d.ResumeTurn)
	return d, err
}

// Learn a new session in the same transaction as the observation that
// identifies it. Replays may confirm the binding but cannot redirect it. The start of
// an agent that the hub runs learns it too: its claim ends only if both agree.
func claimSession(ctx context.Context, c *sql.Conn, k startKey, session string) error {
	if session == "" {
		return errStale
	}
	if _, err := c.ExecContext(ctx, `UPDATE box_starts SET session=? WHERE box=? AND job=? AND session IS NULL AND harness `+inRuns,
		session, k.Box, k.Job); err != nil {
		return err
	}
	return changeOne(ctx, c, `UPDATE box_drivers SET session=?5 WHERE box=?1 AND job=?4
		AND disposition='live' AND (session IS NULL OR session=?5) AND EXISTS
		(SELECT 1 FROM box_starts s JOIN box_instances i USING(box,instance)
		 WHERE s.box=?1 AND s.instance=?2 AND s.start_id=?3 AND s.job=?4 AND i.retired_at IS NULL
		 AND (s.session=?5 OR s.harness NOT `+inRuns+`))`,
		k.Box, k.Instance, k.ID, k.Job, session)
}

// Only a ready attempt replaces an outstanding Resume target.
const finishDriver = `UPDATE box_drivers AS d SET disposition='ended',
	resume_job=CASE WHEN p.startup='ready' THEN d.job ELSE d.resume_job END,
	resume_turn=CASE WHEN p.startup='ready' THEN d.turn ELSE d.resume_turn END
	FROM box_starts s JOIN box_instances i USING(box,instance)
	LEFT JOIN box_processes p USING(box,instance,process)
	WHERE s.box=?1 AND s.instance=?2 AND d.box=s.box AND d.job=s.job AND d.agent=s.agent AND d.harness=s.harness
	AND d.disposition IN ('live','unknown')`

func endDriver(ctx context.Context, c *sql.Conn, k startKey) error {
	if err := endSends(ctx, c, k.Box, k.Instance, k.Job); err != nil {
		return err
	}
	if err := tell(ctx, c, k, func() error { return runEnded(ctx, c, k) }); err != nil {
		return err
	}
	return changeOne(ctx, c, finishDriver+` AND s.start_id=?3 AND s.job=?4 AND (i.retired_at IS NOT NULL OR
		(p.exit_code IS NOT NULL AND p.forget_state<>'kept'
		AND (s.harness NOT `+inRuns+` OR d.session IS s.session)
		AND NOT EXISTS (SELECT 1 FROM box_inputs w WHERE w.box=p.box AND w.instance=p.instance
			AND w.process=p.process AND w.outcome='pending')
		AND (p.stdout_eof OR p.stdout_gap) AND (p.stderr_eof OR p.stderr_gap)
		AND (p.forget_state='forgotten' OR NOT (p.stdout_gap OR p.stderr_gap))
		AND NOT EXISTS (SELECT 1 FROM box_stream_ranges f WHERE f.box=p.box AND f.instance=p.instance
			AND f.process=p.process AND NOT CASE f.stream WHEN 'stdout' THEN p.stdout_gap ELSE p.stderr_gap END)
		AND p.stdout_gap+p.stderr_gap=(SELECT count(*) FROM box_stream_ranges f
			WHERE f.box=p.box AND f.instance=p.instance AND f.process=p.process AND f.kind='loss')))`, k.Box, k.Instance, k.ID, k.Job)
}
