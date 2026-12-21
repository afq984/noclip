package boxes

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"slices"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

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

var registryTimeout = 30 * time.Second

// scanRegistry runs the registry helper through the box's start issuer and
// reads its whole report within a deadline. A failed, cut or oversized run is
// an error; an incomplete report isn't. A helper that ran to its end is
// forgotten; one that didn't is killed, and its record left for cleanup.
func scanRegistry(ctx context.Context, r *router) (holderReport, error) {
	ctx, cancel := context.WithTimeout(ctx, registryTimeout)
	defer cancel()
	b, err := (records{r.local.db}).load(ctx, r.local.id)
	cmd, err2 := claude.RegistryCommand(b.Home)
	if err = cmp.Or(err, err2); err != nil {
		return holderReport{}, err
	}
	s, err := r.issueStart(ctx, startIntent{Source: "hub", Key: "registry:" + rand.Text(), Kind: "registry", Harness: "claude"},
		func(*start) (client.Command, error) { return cmd, nil })
	if err == nil && s.Outcome != "started" {
		err = fmt.Errorf("registry helper %s", s.Outcome)
	}
	if err != nil {
		return holderReport{}, err
	}
	var out []byte
	var exit *int
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if exit == nil {
			r.client.Signal(ctx, s.Process, syscall.SIGKILL, true)
		} else {
			r.client.Forget(ctx, s.Process)
		}
	}()
	for eof := false; !eof; time.Sleep(20 * time.Millisecond) {
		o, err := r.client.Read(ctx, s.Process, "stdout", int64(len(out)), int64(len(out)))
		if err != nil {
			return holderReport{}, err
		}
		if out, eof = append(out, o.Data...), o.EOF; len(out) > claude.RegistryBound {
			return holderReport{}, claude.ErrRegistry
		}
	}
	for since := uint64(0); exit == nil; {
		snap, err := r.watch(ctx, since, 10*time.Second)
		if err != nil {
			return holderReport{}, err
		}
		for _, p := range snap.Processes {
			if p.Number == s.Process && (p.Exit != nil || p.ExitUnknown) {
				exit = cmp.Or(p.Exit, new(-1000)) // -1000: ended, status unknown
			}
		}
		since = snap.Counter
	}
	if *exit != 0 {
		return holderReport{}, fmt.Errorf("registry helper ended with %d", *exit)
	}
	report, err := claude.ParseRegistry(out)
	return holderReport{report.Holders, report.Complete}, err
}

// startClaude handles user starts. Check the key before scanning, even
// during recovery. The helper needs the same start slot as the agent.
func (r *router) startClaude(ctx context.Context, i startIntent, scan registryScan) (start, error) {
	if i.Kind != "agent" || i.Harness != "claude" {
		return start{}, claude.ErrStart
	}
	if s, err := r.priorStart(ctx, i); !errors.Is(err, sql.ErrNoRows) {
		return s, err
	}
	home, err := r.checkClaude(ctx, i, scan)
	if err != nil {
		// A concurrent copy may itself be the holder. On success
		// issueStart repeats this lookup before and inside the slot.
		if s, lookup := r.priorStart(ctx, i); !errors.Is(lookup, sql.ErrNoRows) {
			return s, lookup
		}
		return start{}, err
	}
	return r.issueStart(ctx, i, func(s *start) (client.Command, error) {
		return claudeCommand(home, s)
	})
}

func (r *router) checkClaude(ctx context.Context, i startIntent, scan registryScan) (string, error) {
	ctx, done, err := r.begin(ctx, true)
	if err != nil {
		return "", err
	}
	defer done()
	db := records{r.local.db}
	b, err := db.load(ctx, r.local.id)
	if err != nil {
		return "", err
	}
	if b.RuntimeDir != r.local.runtime || b.Instance != r.client.Instance() || b.Phase != "running" {
		return "", errStale
	}
	settings, err := db.settings(ctx, b.ID, b.Launch)
	if err != nil {
		return "", err
	}
	if !slices.Contains(settings.Harnesses, "claude") {
		return "", errors.New("Claude Code is disabled in this box")
	}
	if i.Operation != "create" {
		if scan == nil {
			return "", errors.New("session scan unavailable")
		}
		report, err := scan(ctx, r)
		if err != nil {
			return "", err
		}
		if slices.Contains(report.Holders, i.RequestedSession) {
			return "", errSessionHeld
		}
		if !report.Complete && !i.AcceptIncompleteScan {
			return "", errScanIncomplete
		}
	}
	return b.Home, nil
}

// planStart already copied the origin's choices for Resume.
func claudeCommand(home string, s *start) (client.Command, error) {
	if s.Operation != "resume" {
		s.Starter, s.StockVersion = "owner", 1
		s.SnapshotPolicy = string(claude.SnapshotOff)
		if s.Operation == "create" {
			id, err := claude.NewSession()
			if err != nil {
				return client.Command{}, err
			}
			s.Session, s.SnapshotPolicy = id, string(claude.SnapshotDefault)
		}
		s.Resolved = s.Requested
		if !path.IsAbs(s.Resolved.Folder) {
			s.Resolved.Folder = path.Join(home, s.Resolved.Folder)
		}
		if s.Resolved.Mode == "" || s.Resolved.Mode == "default" {
			s.Resolved.Mode = claude.ModeNoAsk
		}
		s.Resolved.Model = cmp.Or(s.Resolved.Model, "default")
	}
	if s.StockVersion != 1 || s.Starter != "owner" && !addressable(s.Starter) {
		return client.Command{}, claude.ErrStart
	}
	model := s.Resolved.Model
	if model == "default" {
		model = ""
	}
	return claude.Command(home, claude.Start{
		Operation: claude.Operation(s.Operation), Session: s.Session, Snapshot: claude.Snapshot(s.SnapshotPolicy),
		Folder: s.Resolved.Folder, Mode: s.Resolved.Mode, Model: model,
		StockText: "Started by " + s.Starter + " in noclip. The user may talk to you directly. " +
			"When available, use noclip-msg send to message another agent in this box.",
	})
}
