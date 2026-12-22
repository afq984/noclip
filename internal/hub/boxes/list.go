package boxes

import (
	"context"
	"encoding/json"
	"log"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
)

// Listed is every recorded box, in ID order, as a hub that has just started
// knows it: a creation, start or stop that was under way was cut off, and a
// running box has yet to be reconnected. A box whose record can't be read is
// closed, and the log says why.
func Listed(ctx context.Context, db *store.Store) ([]hub.Box, error) {
	if installed, err := hasTables(ctx, db); !installed {
		return nil, err
	}
	rows, err := db.DB.QueryContext(ctx, "SELECT id,label,phase FROM boxes ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []hub.Box
	for rows.Next() {
		v := hub.Box{Harnesses: []string{}, Reason: "closed"}
		if err := rows.Scan(&v.Box, &v.Label, &v.Phase); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // the store has one connection
	r := records{db}
	for i, closed := range out {
		b, err := r.load(ctx, closed.Box)
		v := hub.Box{Box: b.ID, Label: b.Label, Phase: b.Phase}
		if err == nil && (b.Desired == 0 || b.Phase == "deleting") {
			err = json.Unmarshal([]byte(b.initialHarnesses), &v.Harnesses)
		} else if err == nil {
			var s launch.Settings
			s, err = r.settings(ctx, b.ID, b.Desired)
			v.Harnesses = s.Harnesses
		}
		if err != nil {
			log.Printf("box %s is closed, its record can't be read: %v (to stop it: systemctl --user stop noclip-box@%[1]s.service)", closed.Box, err)
			continue
		}
		switch b.Phase {
		case "creating":
			v.Reason = "incomplete"
		case "starting":
			v.Reason = "start_unconfirmed"
		case "stopping":
			v.Reason = "stop_unconfirmed"
		case "running":
			v.Router = "recovering"
		case "stopped":
			// Never launched, and its settings aren't readable where the unit looks.
			if b.Desired == 1 && b.retired == 0 {
				if _, err := launch.ReadSettings(b.ConfigHome, b.ID); err != nil {
					log.Printf("box %s is not installed: %v", b.ID, err)
					v.Reason = "pending_install"
				}
			}
		}
		out[i] = v
	}
	return out, ctx.Err()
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
