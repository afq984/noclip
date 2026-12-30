package boxes

// A box.send that asks for its agent to be resumed (api.md §2.9): the hub
// resumes and holds the message for the new run, so that the app has one
// request to repeat and nothing to join.

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/transcript"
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
func (m *Manager) resumeFor(ctx context.Context, db *store.Store, s *boxSend, q Send, limits sendLimits) error {
	// Nothing is resumed for a message that admission refuses whatever the run.
	if db == nil || !s.valid() || s.HeldMS > sendMaxHeld || len(s.Text) > limits.Text || !commentsFit(s.Text, s.Comments) {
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
		// What admission refuses whatever the run starts nothing either.
		if s.fault, err = m.refusedAnyway(ctx, db, *s, limits.Files); err != nil || s.fault != "" {
			return err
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

// refusedAnyway is why admission would refuse the message for good on any run:
// its harness doesn't take what it has, or a file of it is gone. It errs as
// admission does where a change that it comments on isn't there.
func (m *Manager) refusedAnyway(ctx context.Context, db *store.Store, s boxSend, files *Attachments) (reason string, err error) {
	harness, err := (records{db}).harnessOf(ctx, s.Box, s.Agent)
	if err != nil {
		return "", err
	}
	onChange := slices.ContainsFunc(s.Comments, func(c transcript.Comment) bool { return c.Change != nil })
	if (files == nil || !report(harness).Files) &&
		(len(s.Blocks) > 0 || onChange || s.Box == launch.HostID && len(s.Comments) > 0) {
		return "not_supported", nil
	}
	err = db.Tx(ctx, func(c *sql.Conn) error {
		if len(s.Blocks) > 0 {
			ids, ok := attached(s.Blocks)
			if !ok {
				return sendError("bad_request")
			}
			if _, reason, err = files.uploads(ctx, c, s.Device, ids); err != nil || reason != "" {
				return err
			}
		}
		return checkRevisions(ctx, c, s)
	})
	return reason, err
}
