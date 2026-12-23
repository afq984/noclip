package notify

// Pushes for agents in boxes, the host's included. Their facts come from the
// hub's records, and what has been pushed for them outlives the hub process.

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/hub"
)

// boxAgent pushes what a box's agent is due. One that another agent started,
// and one whose box the hub doesn't see now, gets nothing and loses nothing.
func (n *Manager) boxAgent(ctx context.Context, now time.Time, a hub.Agent, badge int, resolved []string) error {
	if a.Stale || a.StartedBy != "" {
		return nil
	}
	episode, since, err := n.asking(ctx, now, a)
	if err != nil || episode == "" || now.Sub(since) < n.NeedsDelay {
		return err
	}
	if a.Name == "" { // as the app names it
		a.Name = path.Base(a.Cwd)
	}
	return n.needsYou(ctx, now, a, episode, badge, resolved)
}

// asking is the blocked period the agent is in, "" for none. It lasts while one
// question seen in it is still open, so more questions don't push again. An
// agent whose status can't be told keeps its period.
func (n *Manager) asking(ctx context.Context, now time.Time, a hub.Agent) (episode string, since time.Time, err error) {
	var open string
	var at int64
	err = n.Store.DB.QueryRowContext(ctx, "SELECT episode,open,since FROM notify_questions WHERE machine=? AND agent=?", a.M, a.Term).Scan(&episode, &open, &at)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", since, err
	}
	if a.Status == "idle" || a.Status == "working" {
		if found {
			_, err = n.Store.DB.ExecContext(ctx, "DELETE FROM notify_questions WHERE machine=? AND agent=?", a.M, a.Term)
			return "", since, err
		}
		return "", since, nil
	}
	if a.Status != "blocked" || len(a.Questions) == 0 {
		return "", since, nil
	}
	ids := make([]string, len(a.Questions))
	for i, q := range a.Questions {
		ids[i] = q.ID
	}
	before := strings.Split(open, ",")
	if !found || !slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(before, id) }) {
		episode, at = ids[0], now.UnixMilli()
	} else if open == strings.Join(ids, ",") {
		return episode, time.UnixMilli(at), nil
	}
	_, err = n.Store.DB.ExecContext(ctx, "INSERT OR REPLACE INTO notify_questions(machine,agent,episode,open,since) VALUES(?,?,?,?,?)",
		a.M, a.Term, episode, strings.Join(ids, ","), at)
	return episode, time.UnixMilli(at), err
}

// boxPayload words a push about a box's agent. There is no dialog to answer
// from it: the tap opens the conversation.
func (n *Manager) boxPayload(out map[string]any, a hub.Agent, show bool) {
	box := a.Box.Box
	if b, ok := n.State.ListedBox(box); ok && b.Label != "" {
		box = b.Label
	}
	out["url"] = "/a/" + url.PathEscape(a.M) + "/" + url.PathEscape(a.Term)
	out["body"] = box + " · " + a.HarnessName
	if show && a.Status == "blocked" && len(a.Questions) > 0 && len(a.Questions[0].Parts) > 0 {
		out["title"] = a.Name + " has a question"
		r := []rune(a.Questions[0].Parts[0].Question + " · " + box)
		out["body"] = string(r[:min(120, len(r))])
	}
}
