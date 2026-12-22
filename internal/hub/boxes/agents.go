package boxes

import (
	"cmp"
	"context"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
)

// Agents is box's agents as the app is told them, in ID order, as far as the
// records say. A run's status, turn and questions aren't read yet, and since and
// asOf aren't known. Everything shown comes from the saved start, never from the
// box's output.
func Agents(ctx context.Context, db *store.Store, box string) ([]hub.Agent, error) {
	if installed, err := hasTables(ctx, db); !installed {
		return nil, err
	}
	rows, err := db.DB.QueryContext(ctx, `SELECT d.agent,d.job,d.harness,d.disposition,coalesce(s.session,''),
		coalesce(s.folder,''),s.outcome,coalesce(p.startup,''),coalesce(p.input_state,'open'),p.exit_code IS NOT NULL,
		coalesce(p.exit_unknown,0),coalesce(p.bad_move,0),d.resume_job IS NOT NULL,d.resume_turn IS NOT NULL,
		coalesce((SELECT f.code FROM box_stream_ranges f WHERE f.box=p.box AND f.instance=p.instance
			AND f.process=p.process AND f.kind='fault' ORDER BY f.code IN ('reset','session_change') DESC LIMIT 1),'')
		FROM box_drivers d JOIN box_starts s USING(box,job)
		LEFT JOIN box_processes p USING(box,instance,process)
		WHERE d.box=? ORDER BY d.agent`, box)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []hub.Agent
	for rows.Next() {
		var agent, job, harness, session string
		var r run
		var resume, lost bool
		a := hub.Agent{M: "box:" + box, Status: "unknown"}
		if err := rows.Scan(&agent, &job, &harness, &r.disposition, &session, &a.Cwd, &r.outcome, &r.startup,
			&r.input, &r.exited, &r.exitUnknown, &r.moved, &resume, &lost, &r.fault); err != nil {
			return nil, err
		}
		a.Term, a.Name, a.Box = agent, agent, &hub.BoxRef{Box: box, Agent: agent}
		a.Kind, a.HarnessName = harness, cmp.Or(harnessNames[harness], harness)
		if session != "" {
			a.Conv = &hub.Conv{Key: harness + "/" + session}
		}
		a.Driver = &hub.Driver{Run: job, Resume: resume && r.disposition == "ended"}
		a.Driver.State, a.Driver.Reason = r.driver()
		if lost {
			a.Outcome = "unknown"
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// harnessNames are welcome.boxes' names.
var harnessNames = map[string]string{"claude": "Claude Code", "codex": "Codex"}

// run is what the records hold of an agent's latest attempt.
type run struct {
	disposition, outcome, startup, input, fault string
	exited, exitUnknown, moved                  bool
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
