package boxes

// What was said in another program and an agent went on without, for the app to
// show until the user has dealt with it (elsewhere.go finds it).

import (
	"context"
	"errors"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
	rows "github.com/afq984/noclip/internal/transcript/claude"
)

// saidRow is an elsewhere_said row.
type saidRow struct {
	session, own, said  string
	first, last         int64
	terminal, dismissed bool
	since               int64
}

// app is what the app is told of it.
func (s saidRow) app() *hub.BoxElsewhere {
	if s.said == "" || s.dismissed {
		return nil
	}
	return &hub.BoxElsewhere{State: "both", Said: s.said, Terminal: s.terminal, Since: s.since}
}

// readSaid is what there is of a box's agents, for the sessions they have now.
func readSaid(ctx context.Context, db *store.Store, box string) (map[string]saidRow, error) {
	found, err := db.DB.QueryContext(ctx, `SELECT e.agent,e.session,e.own,e.said,e.first,e.last,e.terminal,e.since,e.dismissed
		FROM elsewhere_said e JOIN box_drivers d USING(box,agent) WHERE e.box=? AND e.session=d.session`, box)
	if err != nil {
		return nil, err
	}
	defer found.Close()
	all := make(map[string]saidRow)
	for found.Next() {
		var agent string
		var s saidRow
		if err := found.Scan(&agent, &s.session, &s.own, &s.said, &s.first, &s.last, &s.terminal, &s.since, &s.dismissed); err != nil {
			return nil, err
		}
		all[agent] = s
	}
	return all, found.Err()
}

// saveSaid saves what there is now of one agent; nothing if that has no words.
func saveSaid(ctx context.Context, db *store.Store, box, agent string, s saidRow) (err error) {
	if s.said == "" {
		_, err = db.DB.ExecContext(ctx, "DELETE FROM elsewhere_said WHERE box=? AND agent=?", box, agent)
	} else {
		_, err = db.DB.ExecContext(ctx, "INSERT OR REPLACE INTO elsewhere_said(box,agent,session,own,said,first,last,terminal,since,dismissed) VALUES(?,?,?,?,?,?,?,?,?,?)",
			box, agent, s.session, s.own, s.said, s.first, s.last, s.terminal, s.since, s.dismissed)
	}
	return err
}

// ErrNotSaid means that what an app names isn't what an agent's elsewhere has now.
var ErrNotSaid = errors.New("nothing by that ID was said elsewhere")

// DismissSaid ends the state "both" of an agent, once the user has seen what was
// said up to the row said. A second time it changes nothing.
func DismissSaid(ctx context.Context, db *store.Store, box, agent, said string) error {
	done, err := db.DB.ExecContext(ctx, "UPDATE elsewhere_said SET dismissed=1 WHERE box=? AND agent=? AND said=?", box, agent, said)
	if err != nil {
		return err
	}
	if n, err := done.RowsAffected(); n > 0 || err != nil {
		return err
	}
	return ErrNotSaid
}

// ReadSaid reads the words that a dismissal of said would end.
func ReadSaid(ctx context.Context, db *store.Store, box, agent, said string) ([]claude.Words, error) {
	all, err := readSaid(ctx, db, box)
	if err != nil {
		return nil, err
	}
	s := all[agent]
	if s.said != said || said == "" || s.dismissed {
		return nil, ErrNotSaid
	}
	var home string
	if err := db.DB.QueryRowContext(ctx, "SELECT home FROM boxes WHERE id=?", box).Scan(&home); err != nil {
		return nil, err
	}
	path, err := rows.Find(home, s.session)
	if err != nil {
		return nil, err
	}
	words, err := claude.ReadWords(path, s.own, s.first, said)
	if err == nil && len(words) == 0 {
		err = errors.New("the rows have no text")
	}
	return words, err
}
