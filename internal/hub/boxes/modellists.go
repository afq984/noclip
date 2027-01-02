package boxes

// The models that each harness offers a new agent: one list for the host and all boxes, whose
// programs and logins are the host's.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

const maxOffered = 24 << 10 // a list as it's saved: a box tells those of three harnesses, and Claude Code's twice

// offered is a harness's list. A damaged one offers nothing, and the log says so: agents start
// without one.
func (r records) offered(ctx context.Context, harness string) ([]adapter.Model, error) {
	list, _, err := readOffered(ctx, r.db.DB, harness)
	return list, err
}

// readOffered also says whether the harness's own server answered when it was last asked.
func readOffered(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, harness string) (list []adapter.Model, asked bool, err error) {
	var said string
	err = db.QueryRowContext(ctx, "SELECT list,asked FROM harness_lists WHERE harness=?", harness).Scan(&said, &asked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if err := json.Unmarshal([]byte(said), &list); err != nil {
		log.Printf("no models of %s are offered, the saved list can't be read: %v", harness, err)
		return nil, false, nil
	}
	return list, asked, nil
}

// usualEffort is the effort that goes with a model where none is picked, or "" if the harness
// lists none for it. Codex would take the one in config.toml, which is for the model there: with
// another it can turn that model's reasoning off (measured with 0.177.3).
func (r records) usualEffort(ctx context.Context, harness, model string) (string, error) {
	list, err := r.offered(ctx, harness)
	m, _ := listedModel(list, model)
	return m.Usual, err
}

// addOffered adds what an agent's harness lists as the agent starts. That can be the list built
// into an older program, or into one without network, and nothing in it says so. So it takes no
// model out and changes none, and it adds none once the harness's server has told them all.
func addOffered(ctx context.Context, c *sql.Conn, k child, payload []byte) error {
	var said struct{ Models []adapter.Model }
	json.Unmarshal(payload, &said) // what is damaged is as if it weren't said
	if len(said.Models) == 0 {
		return nil
	}
	var harness string
	if err := c.QueryRowContext(ctx, "SELECT harness FROM box_starts WHERE box=? AND job=?", k.Box, k.Job).Scan(&harness); err != nil {
		return err
	}
	had, asked, err := readOffered(ctx, c, harness)
	if err != nil || asked {
		return err
	}
	return writeOffered(ctx, c, harness, joined(had, said.Models), false)
}

// saveOffered saves what a harness told when it was asked for its models. Only its server's answer
// takes one out. Without that it's the list built into the program, which has the newer words for
// the models that it names.
func saveOffered(ctx context.Context, c *sql.Conn, harness string, told []adapter.Model, server bool) error {
	var had []adapter.Model
	if !server {
		var err error
		if had, _, err = readOffered(ctx, c, harness); err != nil {
			return err
		}
	}
	return writeOffered(ctx, c, harness, joined(told, had), server)
}

// joined is the first list and after it what only the other one has, as far as there's room.
func joined(first, other []adapter.Model) (list []adapter.Model) {
	for _, m := range slices.Concat(first, other) {
		if _, ok := listedModel(list, m.Value); ok {
			continue
		}
		if b, err := json.Marshal(append(list, m)); err != nil || len(b) > maxOffered {
			break
		}
		list = append(list, m)
	}
	return list
}

func writeOffered(ctx context.Context, c *sql.Conn, harness string, list []adapter.Model, asked bool) error {
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return changeOne(ctx, c, `INSERT INTO harness_lists(harness,list,asked) VALUES(?,?,?)
		ON CONFLICT DO UPDATE SET list=excluded.list,asked=excluded.asked`, harness, string(b), asked)
}
