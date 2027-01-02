package boxes

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// claudeTurnEnd is in each frame of Claude Code's that ends a turn. Text within a frame
// has its quotes escaped, so it's never taken for this.
const claudeTurnEnd = `"type":"result"`

// ClaudeModes are what a Claude Code agent can be started in, the default first.
var ClaudeModes = []string{claude.ModeNoAsk}

func claudeCodec() codec {
	return codec{
		harness: Harness{
			Kind: "claude", Name: "Claude Code", Agents: true, Modes: ClaudeModes, Places: []string{"host", "box"},
			Models: true, RereadsLogin: new(true), MidTurn: true, Files: true,
			Commands: []string{"clear", "new", "reset", "compact", "model", "effort"},
			Terminal: []string{"claude", "--resume"}, FolderPrograms: true, Continues: true,
		},
		line: claude.LineVersion, text: claude.LineText, decode: claude.DecodeRead, suspends: claude.Suspends, stderr: claude.Stderr,
		payload: claude.PayloadVersion, turnEnd: claudeTurnEnd, offered: true,
		initLine:   func(id string) (inputLine, error) { return claudeLine(claude.InitializeLine(id)) },
		promptLine: claudePrompt, acceptOlderLines: true, tracksContext: true,
		liveEligibility: func(x *liveLoop, job string) eligibility {
			return func(q claude.Queue) (bool, error) {
				if x.others.share(job, q.Session) {
					return false, nil
				}
				return claude.Eligible(q)
			}
		},
		unsaved: claude.NoConversation,
		encodeHeld: func(id, text string) (inputLine, error) {
			return claudeLine(claude.PromptLine(id, []claude.Block{{Text: text}}))
		},
		needsSessionScan: true, legacyStartRow: true, initOnAdmission: true,
		askModels: claudeAskModels(),
		view:      &unbound, doing: claude.ActivityOf, modes: ClaudeModes, noAsk: claude.ModeNoAsk,
		first: "initialize", last: "initialize", step: func(r *router, ctx context.Context, k child, _ string) (input, error) {
			return r.initialize(ctx, k)
		},
		launch: func(r *router, ctx context.Context, i startIntent, scan registryScan, msg messaging, in startIn) (start, error) {
			return r.startClaude(ctx, i, scan, msg, in)
		},
		dispatch: func(ctx context.Context, c *sql.Conn, g *gate, w *input, turn string) (bool, error) {
			return g.mayDispatch(ctx, c, *w, turn)
		},
		namedModel: namedModel, clears: claude.Clears,
		modelLine: func(id, kind, to string) (inputLine, error) {
			return claudeLine(claude.ModelLine(id, kind, to))
		},
		readAsked: claude.ReadAsked,
		answerLine: func(a adapter.Asked, id, request string, with adapter.Answer) (inputLine, error) {
			return claudeLine(claude.AnswerLine(a, id, request, with))
		},
		interrupt: func(w input, _, _ string) (inputLine, error) { return interruptLine(w.child, w.request, false) },
		stop: func(w input, p adapter.Checkpoint, session, turn string) (inputLine, bool, error) {
			cancel, ok := claude.StopFlags(p, session, turn)
			if !ok {
				return inputLine{}, false, nil
			}
			line, err := interruptLine(w.child, w.request, cancel)
			return line, true, err
		},
		refuse: func(id string, p permission) (inputLine, error) {
			return claudeLine(claude.RefuseLine(id, p.request, p.reason))
		},
	}
}

func claudeAskModels() *question {
	return &question{
		begin: func(home, folder string) (client.Command, []byte, error) {
			cmd, err := claude.Command(home, claude.Start{Operation: claude.Create, Snapshot: claude.SnapshotDefault,
				Session: askID(0), Folder: folder, Mode: claude.ModeNoAsk, StockText: " "}) // no model reads it
			hello, bad := claude.InitializeLine(askID(0))
			return cmd, hello.Bytes, errors.Join(err, bad)
		},
		answers: 1,
		// Or it connects to the MCP servers of the user's account on claude.ai.
		env:   "ENABLE_CLAUDEAI_MCP_SERVERS=false",
		heard: [2]string{".claude.json", "additionalModelOptionsAnsweredAt"},
		again: func(id string) (adapter.Line, error) { return claude.ModelLine(id, "models", "") },
	}
}

// The helper reports session IDs held by live processes in this box's PID
// domain with matching start times. A partial report can still prove a hold.
type holderReport struct {
	Holders  []string
	Complete bool
}

type registryScan func(context.Context, *router) (holderReport, error)

var (
	errSessionHeld    = errors.New("another Claude Code process holds this session")
	errScanIncomplete = errors.New("incomplete session scan requires user acceptance")
)

// scanRegistry runs the registry helper and reads its whole report. A failed,
// cut or oversized run is an error. An incomplete report isn't.
func scanRegistry(ctx context.Context, r *router) (holderReport, error) {
	out, err := r.runHelper(ctx, "registry", claude.RegistryBound, claude.RegistryCommand)
	if err != nil {
		return holderReport{}, err
	}
	report, err := claude.ParseRegistry(out)
	return holderReport{report.Holders, report.Complete}, err
}

// hostCommandLimit lets a host agent's Claude ask for up to 7 days for a
// command, not 2 hours: sessions wait that long. A command it asks no time for
// ends as before.
const hostCommandLimit = "BASH_MAX_TIMEOUT_MS=604800000"

// startIn is what a start may have beside its intent: a first message, who asked
// if an agent did, and for a host agent's command the folder with its links
// followed and more of the hub's environment.
type startIn struct {
	folder string
	env    []string
	first  StartMessage
	files  *Attachments // where the first message has files
	asked  *asked
	// unsaved marks a Resume of a session that has nothing saved.
	unsaved bool
	// model and effort are what the user chose for the agent since it began.
	model, effort string
}

func (in startIn) addTo(s *start) {
	s.First, s.files, s.asked, s.unsaved, s.model, s.effort = in.first, in.files, in.asked, in.unsaved, in.model, in.effort
	if in.asked != nil {
		s.Starter = in.asked.Agent
	}
}

// startClaude handles user starts. Check the key before scanning, even
// during recovery. The helper needs the same start slot as the agent.
func (r *router) startClaude(ctx context.Context, i startIntent, scan registryScan, msg messaging, with ...startIn) (start, error) {
	if i.Kind != "agent" || i.Harness != "claude" {
		return start{}, claude.ErrStart
	}
	db := records{r.local.db}
	var saved start
	call, done, err := r.admitTurn(ctx, nil, nil, func(call context.Context) error {
		var err error
		saved, err = db.savedStart(call, r.local.id, i)
		return err
	})
	if done == nil {
		return saved, err
	}
	home, state, err := r.checkClaude(call, i, scan)
	if err != nil {
		// A concurrent copy may itself be the holder. On success
		// issueStart repeats this lookup before and inside the slot.
		defer done()
		if s, lookup := db.savedStart(call, r.local.id, i); !errors.Is(lookup, sql.ErrNoRows) {
			return s, lookup
		}
		return start{}, err
	}
	done()
	return r.issueStart(ctx, i, func(s *start) (client.Command, error) {
		for _, in := range with {
			in.addTo(s)
		}
		cmd, err := claudeCommand(home, s, msg, state)
		for _, in := range with {
			if in.folder != "" && err == nil {
				s.Resolved.Folder, cmd.Dir = in.folder, in.folder
			}
			cmd.Env = append(cmd.Env, in.env...)
		}
		if s.Box == launch.HostID {
			cmd.Env = append(cmd.Env, hostCommandLimit)
		}
		return cmd, err
	})
}

// enabled returns the box's home and the hub's state folder, if the box has a
// harness.
func (r *router) enabled(ctx context.Context, harness string) (home, state string, err error) {
	db := records{r.local.db}
	b, err := db.load(ctx, r.local.id)
	if err != nil {
		return "", "", err
	}
	if b.RuntimeDir != r.local.runtime || b.Instance != r.client.Instance() || b.Phase != "running" {
		return "", "", errStale
	}
	settings, err := db.settings(ctx, b.ID, b.Launch)
	if err != nil {
		return "", "", err
	}
	if !slices.Contains(settings.Harnesses, harness) {
		return "", "", errors.New(report(harness).Name + " is disabled in this box")
	}
	return b.Home, settings.State, nil
}

// checkClaude does the same for Claude Code, unless another process has the session.
func (r *router) checkClaude(ctx context.Context, i startIntent, scan registryScan) (home, state string, err error) {
	if home, state, err = r.enabled(ctx, "claude"); err != nil {
		return "", "", err
	}
	if i.Operation != "create" {
		if scan == nil {
			return "", "", errors.New("session scan unavailable")
		}
		report, err := scan(ctx, r)
		if err != nil {
			return "", "", err
		}
		if slices.Contains(report.Holders, i.RequestedSession) {
			return "", "", errSessionHeld
		}
		if !report.Complete && !i.AcceptIncompleteScan {
			return "", "", errScanIncomplete
		}
	}
	return home, state, nil
}

// claudeCommand builds a start's command, resolving its choices if new: planStart
// already copied the origin's for Resume. msg and state, the hub's state folder,
// are for the run's messaging (messages.go).
func claudeCommand(home string, s *start, msg messaging, state string) (client.Command, error) {
	if s.Operation != "resume" {
		s.begunBy()
		s.SnapshotPolicy = string(claude.SnapshotOff)
		if s.Operation == "create" {
			id, err := claude.NewSession()
			if err != nil {
				return client.Command{}, err
			}
			s.Session, s.SnapshotPolicy = id, string(claude.SnapshotDefault)
		}
		s.Resolved = s.Requested
		s.Resolved.Folder = inHome(home, s.Requested.Folder)
		if s.Resolved.Mode == "" || s.Resolved.Mode == "default" {
			s.Resolved.Mode = claude.ModeNoAsk
		}
		s.Resolved.Model = cmp.Or(s.Resolved.Model, "default")
	}
	if s.StockVersion != 1 && s.StockVersion != 2 || s.Starter != "owner" && !addressable(s.Starter) {
		return client.Command{}, claude.ErrStart
	}
	model := s.Resolved.Model
	if model == "default" {
		model = ""
	}
	// A chosen "default" is said: without it, the user's settings or the session's last
	// model decide.
	model = cmp.Or(s.model, s.Requested.Model, model)
	operation := claude.Operation(s.Operation)
	// A session noclip made itself can be made again under its ID. Claude Code
	// refuses that for a session it has, so nothing can be written over.
	if s.unsaved && s.SnapshotPolicy == string(claude.SnapshotDefault) {
		operation = claude.Create
	}
	cmd, err := claude.Command(home, claude.Start{
		Operation: operation, Session: s.Session, Snapshot: claude.Snapshot(s.SnapshotPolicy),
		Folder: s.Resolved.Folder, Mode: s.Resolved.Mode, Model: model, Effort: cmp.Or(s.effort, s.Requested.Effort),
		StockText: stockText(s), Programs: msg.programs(s.Box),
	})
	if err == nil {
		cmd.Env = append(cmd.Env, msg.env(s.Box, s.Job, state)...)
	}
	return cmd, err
}

// inHome is the folder that a start asks for. ~ is the box's home, as the app writes it.
func inHome(home, folder string) string {
	if rest, ok := strings.CutPrefix(folder, "~/"); ok {
		folder = rest
	} else if folder == "~" {
		folder = ""
	}
	if !path.IsAbs(folder) {
		folder = path.Join(home, folder)
	}
	return folder
}

// begunBy settles whom the agent is told of as its starter, and the version of that text.
func (s *start) begunBy() {
	s.Starter, s.StockVersion = cmp.Or(s.Starter, "owner"), 2
}

// otherHarness says how an agent starts one of another harness, where it can (saveAgentStart).
func otherHarness(s *start) string {
	if !startsIn(s.Box, s.Harness) || s.Resolved.Mode != codecs[s.Harness].noAsk {
		return ""
	}
	suffix := ""
	for _, h := range Harnesses() {
		if h.Kind != s.Harness && h.allows(s.Box) && slices.Contains(strings.Fields(s.has), h.Kind) {
			if suffix == "" {
				suffix = " like you"
			}
			a := " a "
			if strings.ContainsAny(h.Name[:1], "AEIOU") {
				a = " an "
			}
			suffix += ", or with `--harness " + h.Kind + "`" + a + h.Name + " agent"
		}
	}
	return suffix
}

// stockText tells an agent that it runs in noclip. Every start words it anew, for the
// version the agent began with.
func stockText(s *start) string {
	stock := "Started by " + s.Starter + " in noclip. The user may talk to you directly. "
	if s.StockVersion == 1 {
		stock += "When available, use noclip-api send to message another agent in this box."
	} else {
		stock += "`noclip-api start --name NAME` starts an agent" + otherHarness(s) + ", and `noclip-api send ID` writes to one you started, " +
			"or to your `starter`; both read the text on stdin. `noclip-api list` shows yours (`--json` for JSON), " +
			"`noclip-api models` lists models and efforts, and `noclip-api start --help` lists start flags. " +
			"`noclip-api rename --name NAME` renames you, or with an ID after the name one you started. " +
			"End your turn instead of waiting or polling. noclip wakes you when an agent you started ends its turn."
		if s.Starter != "owner" {
			stock += " Your starter gets your last message when your turn ends: use send only for what can't wait."
		}
		// Version 2 describes the commands available from the serving hub,
		// just as otherHarness names the harnesses it currently offers.
		stock += " For changes worth the user's review, run `noclip-api present --title \"…\" --jj REV` on its own in the foreground. " +
			"Replace `--jj REV` with `OLD NEW` or omit it and pipe in `git diff`. " +
			"It doesn't wait for feedback. Ask if you need an answer. After addressing comments, present again with `--change ID`."
	}
	// The app shows the file, from the box or the host. Of what Claude Code read on the host it
	// also has the picture as it was then, for when the file is changed or gone (seePictures).
	read := ""
	if s.Box == launch.HostID && s.Harness == "claude" {
		read = "Read it, then "
	}
	return stock + " To show the user a picture, " + read + "write ![what it shows](path)." + s.mounts
}

var modelMessage = regexp.MustCompile(`^/model\s+(\S+)\s*$`)

// namedModel is the model that a message chooses, if it takes effect, or "".
func namedModel(text string) string {
	if m := modelMessage.FindStringSubmatch(text); m != nil && claude.Word(m[1]) {
		return m[1]
	}
	return ""
}

// Read the head and its history on the allocating connection. A missing
// or foreign input must fail the scan, never silently return queue space.
func (g *gate) mayDispatch(ctx context.Context, c *sql.Conn, w input, turn string) (bool, error) {
	if g.eligible == nil {
		return false, errStale
	}
	var head uint64
	err := c.QueryRowContext(ctx, `SELECT min(hub_id) FROM box_requests INDEXED BY box_request_held
		WHERE box=?1 AND job=?2 AND state='held' AND NOT EXISTS
		(SELECT 1 FROM devices WHERE id=?3 AND revoked_at IS NOT NULL)`, w.Box, w.Job, w.Source).Scan(&head)
	if err != nil || head != w.HubID {
		return false, err
	}
	q := claude.Queue{CandidateBytes: w.LineBytes, Turn: turn}
	if err := c.QueryRowContext(ctx, `SELECT stdout_consumed,stderr_consumed,coalesce(adapter_version,0),adapter_state,s.session
		FROM box_processes p JOIN box_starts s USING(box,instance,process)
		WHERE box=?1 AND instance=?2 AND process=?3 AND NOT EXISTS
		(SELECT 1 FROM box_inputs WHERE box=?1 AND instance=?2 AND process=?3 AND outcome='pending')`,
		w.Box, w.Instance, w.Process).Scan(&q.Stdout, &q.Stderr, &q.Version, &q.State, &q.Session); err != nil {
		return false, err
	}
	open, err := json.Marshal(g.open)
	if err != nil {
		return false, err
	}
	written := writtenAll
	if g.next != 0 {
		written = writtenSince
	}
	rows, err := c.QueryContext(ctx, written, w.Box, w.Instance, w.Process, w.Job, g.next, string(open))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var ids []uint64 // of q.Written
	for rows.Next() {
		var id uint64
		var p claude.WrittenPrompt
		var e claude.PromptEvent
		var outcome string
		if err := rows.Scan(&id, &p.LineID, &p.LineBytes, &outcome, &e.Kind, &e.Turn, &e.Version, &e.Payload, &e.Result); err != nil {
			return false, err
		}
		if outcome != "written" {
			return false, errStale
		}
		n := len(q.Written)
		if n == 0 || q.Written[n-1].LineID != p.LineID {
			q.Written, ids = append(q.Written, p), append(ids, id)
		}
		if e.Kind != "" {
			last := &q.Written[len(q.Written)-1]
			last.Events = append(last.Events, e)
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	q.Clears = w.clears()
	if len(ids) > 0 {
		if err := c.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM agent_clears WHERE box=? AND hub_id=?)",
			w.Box, ids[len(ids)-1]).Scan(&q.Cleared); err != nil {
			return false, err
		}
	}
	ok, err := g.eligible(q)
	if err != nil {
		return false, err
	}
	// Holds go in the order of their IDs, so no other message before w will.
	g.next, g.open = w.HubID, nil
	for i, p := range q.Written {
		if !p.Released() || i == len(ids)-1 {
			g.open = append(g.open, ids[i])
		}
	}
	return ok, nil
}

// What a run was written, with what Claude Code said of each: all of it, or what
// a gate hasn't seen released.
const (
	writtenAll   = `SELECT ` + writtenRow + ` FROM box_requests r INDEXED BY box_request_job ` + writtenRest
	writtenSince = `SELECT ` + writtenRow + ` FROM (SELECT value AS hub_id FROM json_each(?6)
		UNION SELECT hub_id FROM box_requests WHERE box=?1 AND hub_id>=?5) n
		CROSS JOIN box_requests r ON r.hub_id=n.hub_id ` + writtenRest
	writtenRow = `r.hub_id,r.line_id,r.line_bytes,coalesce(i.outcome,''),coalesce(e.kind,''),coalesce(e.turn,''),coalesce(e.version,0),e.payload,
		e.kind='listed' AND EXISTS (SELECT 1 FROM box_events x INDEXED BY box_event_turn WHERE x.box=?1 AND x.instance=?2 AND x.process=?3
			AND x.kind='result' AND x.turn=e.turn AND x.decision='applied' AND x.stream='stdout' AND x.end_offset>e.end_offset) IS TRUE`
	writtenRest = `LEFT JOIN box_inputs i ON i.box=r.box AND i.source=r.source AND i.request_key=r.request_key
			AND i.instance=?2 AND i.process=?3
		LEFT JOIN box_events e INDEXED BY box_event_match ON e.box=r.box AND e.instance=?2 AND e.process=?3 AND e.matched_hub_id=r.hub_id
			AND e.stream='stdout' AND e.decision='applied' AND e.correlation=r.line_id AND e.kind IN ('receipt','listed')
		WHERE r.box=?1 AND r.job=?4 AND r.kind='message' AND r.state='dispatched'
		ORDER BY r.hub_id,e.end_offset,e.ordinal`
)

// A pure decision on the allocation transaction's snapshot. A false
// result leaves the head on hold until a later observation or settlement.
type eligibility func(claude.Queue) (bool, error)

func interruptLine(k child, q request, cancel bool) (inputLine, error) {
	l, err := claudeLine(claude.InterruptLine(adapter.LineID(k.Box, q.Source, q.Key), cancel))
	l.CancelQueued = cancel
	return l, err
}

func claudeLine(line adapter.Line, err error) (inputLine, error) {
	return inputLine{LineID: line.ID, LineVersion: claude.LineVersion, Body: line.Bytes}, err
}

func claudePrompt(id string, blocks []promptBlock) (inputLine, error) {
	parts := make([]claude.Block, len(blocks))
	for i, b := range blocks {
		switch {
		case b.Kind == "text" && b.MediaType == "":
			parts[i].Text = string(b.Data)
		case b.Kind == "image":
			parts[i].MediaType, parts[i].Data = b.MediaType, b.Data
		default:
			return inputLine{}, errStale
		}
	}
	return claudeLine(claude.PromptLine(id, parts))
}
