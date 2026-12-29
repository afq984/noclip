package boxes

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/hub/changes"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// The success line from noclip-msg. A result with two such lines can't
// name just one card. Redirected output needs no guess based on the clock.
var presentedLine = regexp.MustCompile(`(?m)^Presented change (c[1-9][0-9]*), revision ([1-9][0-9]*) \(([1-9][0-9]*) files?, \+([0-9]+) −([0-9]+)\)\. The user can open it (?:under Changes|in this conversation)\. For a new version, present again with --change (c[1-9][0-9]*)\.\r?$`)

func (m *Manager) markPresented(ctx context.Context, k viewKey, past transcript.Key, entries []conv.Entry) {
	if !changes.Host.Load() || k.box != "host" {
		return
	}
	for _, entry := range entries {
		for _, e := range entry.Events {
			r := e.Result
			if r == nil || !strings.Contains(r.Text, "Presented change ") {
				continue
			}
			lines := presentedLine.FindAllStringSubmatch(r.Text, 2)
			if len(lines) != 1 {
				continue
			}
			fields := lines[0]
			n, ok := changes.Number(fields[1])
			rev, err := strconv.Atoi(fields[2])
			if !ok || err != nil || fields[1] != fields[6] {
				continue
			}
			card := &transcript.Presented{Change: fields[1], Revision: rev}
			var info transcript.ChangeInfo
			// An agent may resume an earlier agent's session. In a past view
			// only the harness and session are known. Deletion erases both.
			err = m.store.DB.QueryRowContext(ctx, `SELECT p.deleted,coalesce(r.title,''),coalesce(r.at,0),
    coalesce(r.files,0),coalesce(r.added,0),coalesce(r.removed,0)
    FROM presented_changes p LEFT JOIN change_revisions r ON r.box=p.box AND r.number=p.number AND r.revision=?3
    WHERE p.box=?1 AND p.number=?2 AND (p.deleted OR r.agent=?4 OR
    (r.session<>'' AND ((r.harness,r.session)=(?5,?6) OR (r.harness,r.session) IN
    (SELECT harness,session FROM box_drivers WHERE box=?1 AND agent=?4))))`,
				k.box, n, rev, k.agent, past.Agent, past.Session).Scan(&card.Deleted, &info.Title, &info.At, &info.Files, &info.Added, &info.Removed)
			if err != nil {
				continue
			}
			if !card.Deleted {
				if fields[3] != strconv.Itoa(info.Files) || fields[4] != strconv.Itoa(info.Added) || fields[5] != strconv.Itoa(info.Removed) {
					continue
				}
				card.ChangeInfo = &info
			}
			r.Presented = card
		}
	}
}
