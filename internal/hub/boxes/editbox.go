package boxes

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/box/launch"
)

// editBox runs edit in box id's turn, so that no start or deletion goes on meanwhile. What it
// changes reaches a running box at its next start.
func (m *Manager) editBox(ctx context.Context, s Setup, id string, edit func(records, box) error) error {
	if !disposable.MatchString(id) || s.Unboxed || s.NoBoxes {
		return errStale
	}
	r, done, err := m.takeTurn(ctx, s, CreateRequest{}, id, nil, false)
	if err != nil {
		return err
	}
	defer done()
	b, err := r.load(ctx, id)
	if err != nil {
		return err
	}
	if b.Phase == "deleting" || b.Phase == "creating" {
		return errStale
	}
	if err := edit(r, b); err != nil {
		return err
	}
	m.changed(id, nil)
	return nil
}

// SetHarness gives box id a harness from its next start on, or takes back one that it hasn't started
// with yet. It is done if the box is so already.
func (m *Manager) SetHarness(ctx context.Context, s Setup, id, name string, on bool) error {
	return m.editBox(ctx, s, id, func(r records, b box) error {
		settings, err := r.settings(ctx, id, b.Desired)
		if err != nil || slices.Contains(settings.Harnesses, name) == on {
			return err
		}
		if on {
			if s.CheckHarness != nil {
				if err := s.CheckHarness(name); err != nil {
					return err
				}
			}
			settings.Harnesses = append(settings.Harnesses, name)
			return r.configure(ctx, b, settings)
		}
		if _, added, err := r.harnesses(ctx, b); err != nil || !slices.Contains(added, name) {
			return cmp.Or(err, errStale)
		}
		settings.Harnesses = slices.DeleteFunc(settings.Harnesses, func(h string) bool { return h == name })
		return r.configure(ctx, b, settings)
	})
}

// harnesses are those that box b has, and those it was given since and has only from its next start on.
func (r records) harnesses(ctx context.Context, b box) (has, added []string, err error) {
	s, err := r.settings(ctx, b.ID, b.Desired)
	if err != nil || b.ID == launch.HostID {
		return s.Harnesses, nil, err
	}
	untried, err := r.untried(ctx, b, s.Harnesses)
	if err != nil {
		return nil, nil, err
	}
	var runs launch.Settings
	if b.Launch != 0 && len(untried) > 0 {
		if runs, err = r.settings(ctx, b.ID, b.Launch); err != nil {
			return nil, nil, err
		}
	}
	has = []string{}
	for _, name := range s.Harnesses {
		if slices.Contains(untried, name) && !slices.Contains(runs.Harnesses, name) {
			added = append(added, name)
		} else {
			has = append(has, name)
		}
	}
	return has, added, nil
}

// untried are those of the names whose login was never copied into box b, nor tried to: it wasn't made
// with them. Each harness that is added gets one try, as the box first runs with it (firstLogins).
func (r records) untried(ctx context.Context, b box, names []string) ([]string, error) {
	var tried []string
	if err := json.Unmarshal([]byte(b.initialHarnesses), &tried); err != nil {
		return nil, err
	}
	var copied string
	if err := r.db.DB.QueryRowContext(ctx, "SELECT coalesce(group_concat(harness,' '),'') FROM login_copies WHERE box=?", b.ID).Scan(&copied); err != nil {
		return nil, err
	}
	tried = append(tried, strings.Fields(copied)...)
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return slices.Contains(tried, name) }), nil
}
