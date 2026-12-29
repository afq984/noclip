package boxes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub/changes"
	"github.com/afq984/noclip/internal/msgwire"
)

// OffersChanges keeps the agent's instructions, command and app in step.
func OffersChanges(box string) bool { return box == "host" }

// present reads only the submitted bytes. No label or jj ID names anything
// for the hub to open. Finish parsing before taking the database writer.
func (x *msgServer) present(me asker, q msgwire.Request, line []byte) msgwire.Answer {
	if !OffersChanges(x.box) {
		return sayNo("not_supported", "Presenting changes isn't available here.")
	}
	number, valid := changes.Number(q.Change)
	if !msgKey.MatchString(q.Key) || q.Change != "" && !valid || q.JJ != nil && !q.JJ.Valid() {
		return sayNo("bad_request", "Invalid request key, change or jj IDs.")
	}
	if (q.Change == "" || q.Title != "") && strings.TrimSpace(q.Title) == "" || utf8.RuneCountInString(q.Title) > msgwire.MaxTitle || strings.ContainsFunc(q.Title, unicode.IsControl) {
		return sayNo("bad_request", "Give the change a one-line title of at most 200 characters.")
	}
	files, err := changes.Parse(q.Diff)
	if err != nil {
		return sayNo("bad_request", err.Error())
	}
	a := msgwire.Answer{OK: true, Files: len(files)}
	for _, f := range files {
		a.Added += f.Added
		a.Removed += f.Removed
	}
	digest := sha256.Sum256(line)
	var source any
	if q.JJ != nil {
		b, err := json.Marshal(q.JJ)
		if err != nil {
			return x.fault(me, err)
		}
		source = string(b)
	}
	ctx, cancel := context.WithTimeout(x.ctx, msgAnswer)
	defer cancel()
	err = x.m.store.Tx(ctx, func(c *sql.Conn) error {
		if err := callerRuns(ctx, c, AgentRequest{Box: x.box, Agent: me.agent, Run: me.run}); err != nil {
			return err
		}
		// Replaying the original request also works after a later append and
		// when the hub has no room for even one more byte.
		var saved []byte
		var prior int64
		err := c.QueryRowContext(ctx, `SELECT digest,number,revision,files,added,removed FROM change_revisions WHERE box=? AND run=? AND request_key=?`, x.box, me.run, q.Key).Scan(&saved, &prior, &a.Revision, &a.Files, &a.Added, &a.Removed)
		if err == nil {
			if !bytes.Equal(saved, digest[:]) {
				return ErrKeyReused
			}
			a.Change = fmt.Sprintf("c%d", prior)
			a.Others, a.Several, err = changes.Others(ctx, c, x.box, me.agent, prior, a.Revision)
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var used int64
		if err := c.QueryRowContext(ctx, "SELECT coalesce(sum(bytes),0) FROM change_revisions").Scan(&used); err != nil {
			return err
		}
		if used+int64(len(q.Diff)) > changes.Limit {
			return notAllowed{"limit", "Changes has reached 100 MiB. Ask the user to delete a change before presenting more."}
		}
		if q.Change == "" {
			if err := c.QueryRowContext(ctx, `INSERT INTO presented_changes(box,number)
			SELECT ?,coalesce(max(number),0)+1 FROM presented_changes WHERE box=? RETURNING number`, x.box, x.box).Scan(&number); err != nil {
				return err
			}
		} else {
			var title string
			err := c.QueryRowContext(ctx, `SELECT revision,title FROM change_revisions JOIN presented_changes USING(box,number)
			WHERE box=? AND number=? AND deleted=0 ORDER BY revision DESC LIMIT 1`, x.box, number).Scan(&a.Revision, &title)
			if errors.Is(err, sql.ErrNoRows) {
				return notAllowed{"not_found", "That change isn't here. Present a new change with --title."}
			}
			if err != nil {
				return err
			}
			if q.Title == "" {
				q.Title = title
			}
		}
		a.Revision++
		a.Change = fmt.Sprintf("c%d", number)
		var accepted int64
		if err := c.QueryRowContext(ctx, `INSERT INTO change_revisions(box,number,revision,agent,run,harness,session,request_key,digest,title,at,files,added,removed,bytes,parser,jj)
			SELECT box,?,?,agent,job,harness,session,?,?,?,?,?,?,?,?,1,? FROM box_drivers WHERE box=? AND job=? RETURNING accepted`,
			number, a.Revision, q.Key, digest[:], q.Title, time.Now().UnixMilli(), a.Files, a.Added, a.Removed, len(q.Diff), source, x.box, me.run).Scan(&accepted); err != nil {
			return err
		}
		if _, err = c.ExecContext(ctx, "INSERT INTO change_diffs(accepted,diff) VALUES(?,?)", accepted, q.Diff); err != nil {
			return err
		}
		a.Others, a.Several, err = changes.Others(ctx, c, x.box, me.agent, number, a.Revision)
		return err
	})
	if errors.Is(err, ErrCallerGone) {
		return sayNo(msgwire.BadToken, "The run is no longer active.")
	}
	if err != nil {
		return x.fault(me, err)
	}
	return a
}
