package boxes

// Which of a conversation's user messages an agent wrote. In Claude Code's file
// an agent's message is a prompt like any other, and the box writes that file,
// so what a row says of itself isn't enough: the hub's records say what agents
// sent (api.md §2.9, "Conversations").

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// noclipTag begins the line that noclip puts above an agent's text, and each of
// its own notices to an agent. noclipSource begins the source of the latter.
const (
	noclipTag    = "[noclip] "
	noclipSource = "noclip:"
	headingStart = noclipTag + "Not from the user. From "
	headingEnd   = ". Its message is every line that starts with >:"
)

// promptRecord is what the records say of one line.
type promptRecord struct {
	source, kind string
	event        string // a notice's
	sum          []byte // of what was sent, without noclip's line and marks
	files        []transcript.File
	words        string // the user's own, of a message with comments
	comments     []transcript.Comment
	// of the first message of a run: who cut off the work before it
	interrupted string
}

// mark is what a reading of a conversation adds to its entries, which are copies.
func (m *Manager) mark(k viewKey, entries []conv.Entry, known map[string]promptRecord) {
	m.markAgents(k, entries, known)
	m.listFiles(k, entries)
	m.markPresented(m.ctx, k, transcript.Key{}, entries)
}

// markAgents splits joined messages, and sets From on those that aren't all the
// user's. In doubt it marks: the user's words shown as mixed do no harm, an
// agent's shown as the user's do. It changes only what a copy of an entry may
// change, and which events the entry has.
//
// known is what the records said to the same reader before, and gets what they
// say now. So a message once split stays split, also while they can't be read: an
// update with fewer events for it would leave the others on the screen.
func (m *Manager) markAgents(k viewKey, entries []conv.Entry, known map[string]promptRecord) {
	m.markAgentsWithin(m.ctx, k, entries, known)
}

// markAgentsWithin is markAgents for a reader whose context is ctx: once that
// ended, it doesn't ask the records. It returns why they couldn't be read.
func (m *Manager) markAgentsWithin(ctx context.Context, k viewKey, entries []conv.Entry, known map[string]promptRecord) error {
	said := userMessages(entries)
	var ids []string
	for _, u := range said {
		ids = append(ids, u.Sends...)
	}
	if len(said) == 0 {
		return nil
	}
	// Read after the entries: a line is saved before its box gets it, so
	// whatever they hold is here.
	var records map[string]promptRecord
	err := ctx.Err()
	if err == nil {
		wait, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if records, err = m.promptRecords(wait, k.box, ids); err != nil {
			log.Printf("box %s: agent %s: who wrote its messages: %v", k.box, k.agent, err)
		}
	}
	maps.Copy(known, records)
	for i := range entries {
		entries[i].Events = splitJoined(entries[i].Events, known)
	}
	for _, u := range userMessages(entries) {
		// A row joined from several prompts names them all, and is filed under
		// the last one's ID.
		notTheUsers := false
		if len(u.Sends) == 1 && known[u.Sends[0]].files != nil {
			// The user sent this one with files: they stand where the note
			// with their paths stood.
			u.Text, u.Files = withoutNote(u.Text), slices.Clone(known[u.Sends[0]].files)
		}
		if len(u.Sends) == 1 && known[u.Sends[0]].comments != nil {
			// Likewise the comments, under the words.
			u.Text, u.Comments = known[u.Sends[0]].words, known[u.Sends[0]].comments
		}
		for _, id := range u.Sends {
			r, ok := known[id]
			notTheUsers = notTheUsers || err != nil && !ok ||
				strings.HasPrefix(r.source, agentSource) || strings.HasPrefix(r.source, noclipSource)
		}
		if len(u.Sends) > 0 {
			u.Interrupted = known[u.Sends[0]].interrupted
		}
		switch {
		case notTheUsers:
			u.From = &transcript.From{Mixed: len(u.Sends) > 1}
			if len(u.Sends) != 1 || len(u.Images) > 0 {
				break
			}
			r := known[u.Sends[0]]
			if agent, ok := strings.CutPrefix(r.source, agentSource); ok {
				if text, ok := underHeading(u.Text, agent); ok {
					u.From.Agent, u.From.Name, u.Text = agent, saidName(u.Text, agent), text
				}
			} else if agent, ok := strings.CutPrefix(r.source, noclipSource); ok {
				if text, ok := underNotice(u.Text, agent); ok {
					*u.From, u.Text = transcript.From{Agent: agent, Name: saidName(u.Text, agent), Event: r.event}, text
				}
			}
		// The records may lack the line: a list of joined prompts could miss
		// one, or the hub's state may be newer than the session. noclip's tag is
		// enough then, except on what the user sent, who can type it too.
		case tagged(u.Text) && !usersOwn(u, known):
			u.From = &transcript.From{Mixed: len(u.Sends) > 1}
		}
	}
	return err
}

func userMessages(entries []conv.Entry) (all []*transcript.UserMsg) {
	for _, e := range entries {
		for _, event := range e.Events {
			if event.User != nil {
				all = append(all, event.User)
			}
		}
	}
	return all
}

// mostParts is how many prompts of one row get an event each. Many more wouldn't
// fit into a page together, whatever is cut (conv.Pages keeps a row whole).
const mostParts = 48

// splitJoined gives each prompt of a joined message an event of its own, as if it had a
// row of its own. Only the records decide: they must know every one of them.
func splitJoined(events []transcript.Event, records map[string]promptRecord) (out []transcript.Event) {
	if len(events) != 1 || events[0].User == nil {
		return events
	}
	u := events[0].User
	if n := len(u.Parts); n < 2 || n > mostParts || n != len(u.Sends) {
		return events
	}
	for i, part := range u.Parts {
		if records[u.Sends[i]].kind != "message" {
			return events
		}
		e := events[0]
		e.ID.N, e.UID = i, part.UID
		e.User = &transcript.UserMsg{Clip: transcript.Clip{Text: part.Text}, Source: u.Source, Mid: u.Mid, Sends: u.Sends[i : i+1]}
		out = append(out, e)
	}
	return out
}

// firstMessage is the line of the first message that the run ?2 of box ?1 was written.
const firstMessage = `SELECT coalesce(f.line_id,'') FROM box_requests f INDEXED BY box_request_job
	WHERE f.box=?1 AND f.job=?2 AND f.kind='message' AND f.state='dispatched' AND NOT EXISTS
	(SELECT 1 FROM box_inputs i WHERE i.box=f.box AND i.source=f.source AND i.request_key=f.request_key AND i.outcome='notWritten')
	ORDER BY f.hub_id LIMIT 1`

// promptRecords reads what the records say of the lines with these IDs in a box.
func (m *Manager) promptRecords(ctx context.Context, box string, ids []string) (map[string]promptRecord, error) {
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	// Lines are indexed within their run, so this looks each up in each of the
	// box's runs, and doesn't grow with all that was ever sent.
	rows, err := m.store.DB.QueryContext(ctx, `SELECT r.line_id,r.source,r.request_key,r.kind,r.body_sha,
		coalesce(c.words,''),coalesce(c.comments,'null'),r.job
		FROM box_starts s CROSS JOIN box_requests r INDEXED BY box_request_line ON r.box=s.box AND r.job=s.job
		LEFT JOIN send_comments c ON c.box=r.box AND c.source=r.source AND c.request_key=r.request_key
		WHERE s.box=?1 AND r.line_id IS NOT NULL AND r.line_id IN (SELECT value FROM json_each(?2))`,
		box, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := map[string]promptRecord{}
	runs := map[string]bool{} // that the lines are of
	for rows.Next() {
		var line, key, comments string
		var r promptRecord
		var job string
		if err := rows.Scan(&line, &r.source, &key, &r.kind, &r.sum, &r.words, &comments, &job); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(comments), &r.comments); err != nil {
			return nil, err
		}
		if about, ok := strings.CutPrefix(key, noticeKey); ok {
			r.event, _, _ = strings.Cut(about, "/")
		}
		records[line] = r
		runs[job] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Once a run, however many of its messages are asked about.
	for job := range runs {
		var line string
		err := m.store.DB.QueryRowContext(ctx, firstMessage, box, job).Scan(&line)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return nil, err
		}
		if r, ok := records[line]; ok {
			if r.interrupted, err = cutBefore(ctx, m.store, box, job, true); err != nil {
				return nil, err
			}
			records[line] = r
		}
	}
	// A record without its files would replace a good one.
	if err := m.sentFiles(ctx, box, string(list), records); err != nil {
		return nil, err
	}
	return records, nil
}

// tagged says whether a line of the text begins as noclip's own do. The tag
// further into a line is somebody speaking of it: an agent's lines have a mark
// before them.
func tagged(text string) bool {
	return slices.ContainsFunc(lines(text), func(line string) bool { return strings.HasPrefix(line, noclipTag) })
}

// usersOwn says whether a message is exactly one that the user sent, by the
// digest that the records keep of it.
func usersOwn(u *transcript.UserMsg, records map[string]promptRecord) bool {
	if len(u.Sends) != 1 || len(u.Images) > 0 {
		return false
	}
	r := records[u.Sends[0]]
	return r.kind == "message" && bytes.Equal(r.sum, promptDigest([]promptBlock{{Kind: "text", Data: []byte(u.Text)}}))
}

// saidName is what noclip's line above a message called the agent: its name
// when that was said, which it keeps however it is renamed. "" without one.
func saidName(text, agent string) string {
	line, _, _ := strings.Cut(text, "\n")
	_, name, _ := strings.Cut(line, agent+`, named "`)
	name, _, _ = strings.Cut(name, `"`) // named leaves a name none
	return name
}

// underHeading is what an agent's message says, without noclip's line naming it
// and the mark on each line. It isn't ok if a line lacks its mark, so that
// something other than the agent's text is there.
func underHeading(text, agent string) (string, bool) {
	line, said, found := strings.Cut(text, "\n\n")
	after, headed := strings.CutPrefix(line, headingStart)
	after, ended := strings.CutSuffix(after, headingEnd)
	_, after, _ = strings.Cut(after, ", ") // past how the two stand to each other
	if !found || !headed || !ended || after != agent && !strings.HasPrefix(after, agent+`, named "`) {
		return "", false
	}
	// A joined row's blocks can end in a newline that the harness added.
	return unquote(strings.TrimSuffix(said, "\n"))
}

// underNotice is what a notice says that its agent said, or was to be told, or ""
// if it says nothing of that. It isn't ok if there is anything else.
func underNotice(text, agent string) (string, bool) {
	line, said, found := strings.Cut(strings.TrimSuffix(text, "\n"), "\n\n")
	about := strings.HasPrefix(line, noticeStart) && strings.Contains(line, ": "+agent) || strings.HasPrefix(line, undeliveredStart+agent)
	if !about || strings.Contains(line, "\n") {
		return "", false
	}
	if !found {
		return "", true
	}
	return unquote(said)
}
