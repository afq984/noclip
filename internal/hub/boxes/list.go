package boxes

import (
	"context"
	"encoding/json"
	"log"
	"slices"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
)

// Listed is every recorded box, in ID order, as a hub that has just started
// knows it: a creation, start or stop that was under way was cut off, and a
// running box has yet to be reconnected.
func Listed(ctx context.Context, db *store.Store) ([]hub.Box, error) {
	if installed, err := hasTables(ctx, db); !installed {
		return nil, err
	}
	rows, err := db.DB.QueryContext(ctx, "SELECT id FROM boxes ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // the store has one connection
	out := make([]hub.Box, len(ids))
	for i, id := range ids {
		if out[i], err = (records{db}).view(ctx, id, nil); err != nil {
			return nil, err
		}
	}
	return out, ctx.Err()
}

// view is one box as the app shows it. last is what the last attempt found;
// with none since the hub started, the record says what was cut off. A box whose
// record can't be read is closed, and the log says why.
func (r records) view(ctx context.Context, id string, last *found) (hub.Box, error) {
	b, err := r.load(ctx, id)
	v := hub.Box{Box: b.ID, Label: b.Label, Phase: b.Phase, Kind: kind(id), Created: b.CreatedAt}
	if err == nil && (b.Desired == 0 || b.Phase == "deleting") {
		err = json.Unmarshal([]byte(b.initialHarnesses), &v.Harnesses)
	} else if err == nil {
		v.Harnesses, v.AddedHarnesses, err = r.harnesses(ctx, b)
	}
	if err != nil {
		if now, again := r.load(ctx, id); again == nil && now != b {
			return r.view(ctx, id, last) // it changed between the two reads
		}
		closed := hub.Box{Box: id, Harnesses: []string{}, Reason: "closed"}
		if err := r.db.DB.QueryRowContext(ctx, "SELECT label,phase,created_at FROM boxes WHERE id=?", id).
			Scan(&closed.Label, &closed.Phase, &closed.Created); err != nil {
			return closed, err
		}
		log.Printf("box %s is closed, its record can't be read: %v (to stop it: systemctl --user stop %s)", id, err, launch.UnitName(id))
		closed.Kind = kind(id)
		return closed, nil
	}
	if kind(id) == "" {
		v.BindMounts = bindRows(b, "") // changed, which knows the run, does it again
	}
	if b.Phase == "deleting" {
		if last != nil && last.Deletion != nil {
			v.Reason, v.Deletion = last.Reason, last.Deletion
		}
		return v, nil
	}
	if v.LoginCopied, err = r.loginsCopied(ctx, id); err != nil {
		return v, err
	}
	for _, h := range Harnesses() {
		if !h.Models || !slices.Contains(v.Harnesses, h.Kind) {
			continue
		}
		offers, err := r.offered(ctx, h.Kind)
		if err != nil {
			return v, err
		}
		if list := Choices(offers); len(list) > 0 {
			if v.ModelsOf == nil {
				v.ModelsOf = make(map[string][]hub.ModelChoice)
			}
			if v.ModelsOf[h.Kind] = list; h.Kind == "claude" {
				v.Models = list
			}
		}
	}
	if b.Phase == "running" {
		v.Router = "recovering"
	}
	if last != nil {
		v.Reason, v.Agent, v.Why = last.Reason, last.Agent, last.Why
		v, err = r.withExit(ctx, b, v)
		fitBoxModels(&v)
		return v, err
	}
	switch b.Phase {
	case "creating":
		v.Reason = "incomplete"
	case "starting":
		v.Reason = "start_unconfirmed"
	case "stopping":
		v.Reason = "stop_unconfirmed"
	case "stopped":
		// Never launched, and its settings aren't readable where the unit looks.
		if b.Desired == 1 && b.retired == 0 {
			if _, err := published(b.ConfigHome, b.ID, launch.Settings{}); err != nil {
				log.Printf("box %s is not installed: %v", b.ID, err)
				v.Reason = "pending_install"
			}
		}
	}
	v, err = r.withExit(ctx, b, v)
	fitBoxModels(&v)
	return v, err
}

// kind marks the host in the app's list. A box has none.
func kind(id string) string {
	if id == launch.HostID {
		return "host"
	}
	return ""
}

// withExit says "exited" of a stopped box that nothing else is said of, if its
// records do.
func (r records) withExit(ctx context.Context, b box, v hub.Box) (hub.Box, error) {
	if b.Phase != "stopped" || v.Reason != "" {
		return v, nil
	}
	var cut bool
	err := r.db.DB.QueryRowContext(ctx, exitRecorded, b.ID).Scan(&cut)
	if cut {
		v.Reason = "exited"
	}
	return v, err
}

// SendVersion is the highest version of a device's box messages, 0 with none.
func SendVersion(ctx context.Context, db *store.Store, device string) (v int64, err error) {
	installed, err := hasTables(ctx, db)
	if installed {
		err = db.DB.QueryRowContext(ctx, "SELECT coalesce(max(version),0) FROM box_sends WHERE device_id=? AND box IS NOT NULL", device).Scan(&v)
	}
	return v, err
}

// A hub that never served boxes has no box tables.
func hasTables(ctx context.Context, db *store.Store) (found bool, err error) {
	err = db.DB.QueryRowContext(ctx, "SELECT count(*)>0 FROM sqlite_schema WHERE name='boxes'").Scan(&found)
	return found, err
}

// loginsCopied is when each harness's login was last copied into the box again.
func (r records) loginsCopied(ctx context.Context, id string) (map[string]int64, error) {
	rows, err := r.db.DB.QueryContext(ctx, "SELECT harness,copied_at FROM login_copies WHERE box=? AND copied_at>0", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var copied map[string]int64
	for rows.Next() {
		var harness string
		var at int64
		if err := rows.Scan(&harness, &at); err != nil {
			return nil, err
		}
		if copied == nil {
			copied = map[string]int64{}
		}
		copied[harness] = at
	}
	return copied, rows.Err()
}
