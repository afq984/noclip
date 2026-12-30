package changes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/transcript"
)

const Limit = 100 << 20

// A revision counts as its diff, title and jj IDs, and as no less than this: its
// rows take room too, however small the diff is.
const RevisionFloor = 4 << 10

// Cost is what a revision takes of Limit.
func Cost(diff, title, jj int) int64 { return int64(max(diff+title+jj, RevisionFloor)) }

// Used is what the changes of one box, or Host's, take of Limit.
func Used(ctx context.Context, c *sql.Conn, box string) (used int64, err error) {
	err = c.QueryRowContext(ctx, `SELECT coalesce(sum(max(?2,bytes+length(CAST(title AS BLOB))+coalesce(length(CAST(jj AS BLOB)),0))),0)
		FROM change_revisions WHERE box=?1`, box, RevisionFloor).Scan(&used)
	return used, err
}

func Number(id string) (int64, bool) {
	s, ok := strings.CutPrefix(id, "c")
	n, err := strconv.ParseInt(s, 10, 64)
	return n, ok && err == nil && n > 0 && strconv.FormatInt(n, 10) == s
}

type Revision struct {
	Revision int `json:"revision"`
	transcript.ChangeInfo
	Agent string `json:"agent"` // that presented it
}

type summary struct {
	Change    string     `json:"change"`
	Bytes     int64      `json:"bytes"`
	Revisions []Revision `json:"revisions"`
}

type List struct {
	Changes []summary `json:"changes"`
	More    int       `json:"more,omitempty"`
	Used    int64     `json:"used"`
	Limit   int64     `json:"limit"`
}

// Listed includes the whole change if any revision belongs to the agent
// or its current conversation. A single very long history must still be
// listed for deletion. Its first revision in the reply gives the total.
func Listed(ctx context.Context, db *store.Store, box, agent string) (List, error) {
	out := List{Changes: []summary{}, Limit: Limit}
	err := db.Tx(ctx, func(c *sql.Conn) error {
		var err error
		if out.Used, err = Used(ctx, c, box); err != nil {
			return err
		}
		// Sort change numbers only. A long history may have many MiB of titles.
		rows, err := c.QueryContext(ctx, `SELECT number,sum(bytes),count(*) OVER () FROM change_revisions
 WHERE box=?1 GROUP BY number HAVING max(agent=?2 OR (harness,session) IN
 (SELECT harness,session FROM box_drivers WHERE box=?1 AND agent=?2 AND session<>''))
 ORDER BY max(accepted) DESC LIMIT 1024`, box, agent)
		if err != nil {
			return err
		}
		defer rows.Close()
		var total int
		left := 60 << 10
		for rows.Next() {
			var number int64
			var entry summary
			if err := rows.Scan(&number, &entry.Bytes, &total); err != nil {
				return err
			}
			entry.Change = fmt.Sprintf("c%d", number)
			left -= 96 // change, bytes, revisions and delimiters
			history, err := c.QueryContext(ctx, `SELECT revision,title,at,files,added,removed,agent FROM change_revisions
   WHERE box=? AND number=? ORDER BY revision DESC`, box, number)
			if err != nil {
				return err
			}
			for history.Next() {
				var r Revision
				if err := history.Scan(&r.Revision, &r.Title, &r.At, &r.Files, &r.Added, &r.Removed, &r.Agent); err != nil {
					history.Close()
					return err
				}
				b, _ := json.Marshal(r)
				left -= len(b) + 1
				if left < 0 {
					break
				}
				entry.Revisions = append(entry.Revisions, r)
			}
			history.Close()
			if err := history.Err(); err != nil {
				return err
			}
			if left < 0 && len(out.Changes) > 0 {
				break
			}
			out.Changes = append(out.Changes, entry)
			if left < 0 {
				break
			}
		}
		out.More = total - len(out.Changes)
		return rows.Err()
	})
	return out, err
}

// maxOthers bounds what Others gives, for an answer that has to stay small.
const maxOthers = 100

// Others are the revisions before rev that another agent presented, the first
// ones first, and whether several agents did. An agent's own are those of its
// conversation too, as in Listed.
func Others(ctx context.Context, c *sql.Conn, box, agent string, n int64, rev int) (out []int, several bool, err error) {
	rows, err := c.QueryContext(ctx, `SELECT revision,agent FROM change_revisions r WHERE box=?1 AND number=?2 AND revision<?3 AND agent<>?4
 AND NOT EXISTS (SELECT 1 FROM box_drivers d WHERE d.box=?1 AND d.agent=?4 AND d.session<>'' AND (d.harness,d.session)=(r.harness,r.session))
 ORDER BY revision LIMIT ?5`, box, n, rev, agent, maxOthers)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var first string
	for rows.Next() {
		var r int
		var by string
		if err := rows.Scan(&r, &by); err != nil {
			return nil, false, err
		}
		if out == nil {
			first = by
		}
		several = several || by != first
		out = append(out, r)
	}
	return out, several, rows.Err()
}

func Latest(ctx context.Context, db *store.Store, box string, n int64, rev int) (int, error) {
	var latest int
	err := db.DB.QueryRowContext(ctx, `SELECT revision FROM change_revisions WHERE box=?1 AND number=?2
    AND EXISTS(SELECT 1 FROM change_revisions WHERE box=?1 AND number=?2 AND revision=?3)
    ORDER BY revision DESC LIMIT 1`, box, n, rev).Scan(&latest)
	return latest, err
}

func Delete(ctx context.Context, db *store.Store, box string, n int64) error {
	return db.Tx(ctx, func(c *sql.Conn) error {
		if err := c.QueryRowContext(ctx, "UPDATE presented_changes SET deleted=1 WHERE box=? AND number=? RETURNING number", box, n).Scan(&n); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx, "DELETE FROM change_revisions WHERE box=? AND number=?", box, n)
		return err
	})
}

type Content struct {
	Title string                `json:"title"`
	At    int64                 `json:"at"`
	Agent string                `json:"agent"` // that presented it
	Files []transcript.FileDiff `json:"files"`
}

var ErrUnreadable = errors.New("unreadable change")

func Read(ctx context.Context, db *store.Store, box string, n int64, rev int) (Content, error) {
	var out Content
	var raw []byte
	var parser, size, count int
	err := db.DB.QueryRowContext(ctx, `SELECT title,at,agent,parser,bytes,files,diff FROM change_revisions LEFT JOIN change_diffs USING(accepted)
 WHERE box=? AND number=? AND revision=?`, box, n, rev).Scan(&out.Title, &out.At, &out.Agent, &parser, &size, &count, &raw)
	if err != nil {
		return out, err
	}
	if parser != 1 || len(raw) != size {
		return out, ErrUnreadable
	}
	out.Files, err = Parse(raw)
	if err != nil || len(out.Files) != count {
		return out, ErrUnreadable
	}
	return out, nil
}
