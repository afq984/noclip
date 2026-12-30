package boxes

// A box.send that asks for its agent to be resumed (api.md §2.9): the hub
// resumes and holds the message for the new run, so that the app has one
// request to repeat and nothing to join.

import (
	"context"
	"database/sql"
	"errors"

	"github.com/afq984/noclip/internal/hub/store"
)

// ResumeRefused is why a message that asked for a resume isn't saved: what
// agent.resume would have answered.
type ResumeRefused struct{ Err error }

func (r ResumeRefused) Error() string { return r.Err.Error() }
func (r ResumeRefused) Unwrap() error { return r.Err }

// resumeFor aims a message at the run that takes it: the one that this message's
// resume, or another's, starts from the run it names. The rid is the resume's
// key, so that a repeat finds both. A message stays the one that was sent: its
// repeat still names the old run.
func (m *Manager) resumeFor(ctx context.Context, db *store.Store, s *boxSend, q Send, text int) error {
	// Nothing is resumed for a message that admission refuses whatever the run.
	if db == nil || !s.valid() || s.HeldMS > sendMaxHeld || len(s.Text) > text || !commentsFit(s.Text, s.Comments) {
		return nil
	}
	if _, found, err := savedSend(ctx, db.DB, *s); found || err != nil {
		return err
	}
	a, err := readAgent(ctx, db, s.Box, s.Agent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var run string
	if a.Driver.Run == s.Run {
		if !a.Driver.Ended() {
			return nil
		}
		run, err = q.Resume(ctx, AgentResume{Device: s.Device, Key: "send/" + s.RID, Box: s.Box, Agent: s.Agent, Run: s.Run,
			AcceptIncompleteScan: q.AcceptIncompleteScan})
		if err != nil && !errors.Is(err, AgentState("run_changed")) {
			return ResumeRefused{err}
		}
	}
	if run == "" { // resumed since the app saw it, or not this run's successor
		err = db.DB.QueryRowContext(ctx, `SELECT d.job FROM box_drivers d JOIN `+starts+` s USING(box,job)
			WHERE d.box=? AND d.agent=? AND s.operation='resume' AND s.expected_job=?`, s.Box, s.Agent, s.Run).Scan(&run)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	s.sum, s.Run = string(s.digest()), run
	return nil
}
