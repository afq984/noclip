package boxes

// What a Start or Stop that isn't ok says (docs/design/api.md §2.9).

import (
	"context"
	"errors"
	"strings"

	"github.com/afq984/noclip/internal/box/launch"
)

// Failure is why a Start or Stop isn't ok, in the contract's words. Any other
// error means the host: the hub can't set up or manage the box.
type Failure struct {
	Code   string // box_failed or outcome_unknown
	Reason string // what the box was found to be, or cancelled
	err    error
}

func (f *Failure) Error() string { return f.Reason + ": " + f.err.Error() }
func (f *Failure) Unwrap() error { return f.err }

var (
	errStopped    = errors.New("a stop overtook the start")
	errStarted    = errors.New("a start overtook the opening")
	errNotStopped = errors.New("box unit still active")
)

// failure is the error for a call that failed with the box found as reason. A
// time limit leaves a start or a stop unknown.
func failure(on bool, reason string, err error) error {
	code := "box_failed"
	if reason == "start_unconfirmed" || reason == "stop_unconfirmed" && !on {
		code = "outcome_unknown"
	}
	return &Failure{code, reason, err}
}

// installed reports whether the box's settings are where its unit looks. A
// check_failed never replaces pending_install.
func installed(b box) bool {
	_, err := published(b.ConfigHome, b.ID, launch.Settings{})
	return err == nil
}

// reaches fails if a box's mounts now reach one of the hub's protected paths, or
// if that can't be told, and says which as the box's reason.
func reaches(s Setup) (reason string, err error) {
	data := s.DataHome + "/noclip"
	reached, err := launch.Reached(launch.Config{Home: s.Home, Data: data, Programs: data + "/box-programs", State: s.Settings.State}, s.Settings.Protect)
	if len(reached) > 0 {
		return "settings_changed", errors.Join(errors.New("the box reaches "+strings.Join(reached, ", ")), err)
	}
	return "check_failed", err
}

// unlocked is the error of a call that never got the box's turn.
func unlocked(ctx context.Context, on bool, err error) error {
	switch {
	case context.Cause(ctx) == errStopped:
		return &Failure{"box_failed", "cancelled", err}
	case errors.Is(err, context.DeadlineExceeded):
		return &Failure{"outcome_unknown", "", err}
	}
	return err
}
