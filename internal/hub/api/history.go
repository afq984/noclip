package api

// History combines local conversation files with the records of agents (api.md §2.3).
// Nothing here is written.

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/history"
)

// Conversations is history.Computer.
type Conversations interface {
	Home() string
	Sessions() []history.Session
	Head(history.Session) (history.Head, bool)
	Converse(key string) (*history.Steps, error)
}

type historyRow struct {
	M           string `json:"m"`
	Key         string `json:"key"`
	Kind        string `json:"kind"`
	Term        string `json:"term"`
	Title       string `json:"title"`
	Label       string `json:"label"`
	Cwd         string `json:"cwd"`
	FirstSeenAt int64  `json:"firstSeenAt"`
	LastSeenAt  int64  `json:"lastSeenAt"`
	EndedAt     *int64 `json:"endedAt"`
	Live        bool   `json:"live"`
	// Open says that conv.open of m and key would give the conversation.
	Open bool `json:"open"`
	// Continue says whether agent.start can go on with the conversation.
	Continue *historyContinue `json:"continue,omitempty"`

	file *history.Session // whose start is still to be read for title and folder
}

type historyContinue struct {
	Box string `json:"box,omitempty"`
	Why string `json:"why,omitempty"`
}

// after orders the list: the latest first, then by machine and key, and by agent those without one.
func after(a, b historyRow) int {
	return cmp.Or(cmp.Compare(b.LastSeenAt, a.LastSeenAt), cmp.Compare(a.M, b.M), cmp.Compare(a.Key, b.Key), cmp.Compare(a.Term, b.Term))
}

type historyCursor struct {
	At      *int64 `json:"at"`
	Machine string `json:"m"`
	Key     string `json:"key"`
	Term    string `json:"term,omitempty"`
}

func (x *connection) history(req map[string]json.RawMessage, id string) {
	limit := get[int](req, "limit")
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	var live *bool
	if raw, ok := req["live"]; ok && json.Unmarshal(raw, &live) != nil {
		x.err(id, "bad_request")
		return
	}
	var cursor historyCursor
	if raw, ok := req["before"]; ok {
		var before *string
		if json.Unmarshal(raw, &before) != nil || before == nil || *before != "" && (json.Unmarshal([]byte(*before), &cursor) != nil || cursor.At == nil || cursor.Machine == "" || cursor.Key == "" && cursor.Term == "") {
			x.err(id, "bad_request")
			return
		}
	}
	var rows []historyRow
	if x.s.Boxes != nil && x.s.Boxes.Off == "" {
		var err error
		rows, err = x.hostRows()
		if err != nil {
			x.err(id, "internal")
			return
		}
		rows = append(rows, x.agentRows(rows)...)
		past, err := x.clearedRows(rows)
		if err != nil {
			x.err(id, "internal")
			return
		}
		rows = append(rows, past...)
	}
	short := func(path string) string { return path }
	if x.s.Files != nil {
		sessions := x.s.Files.Sessions()
		written(rows, sessions)
		hosted, err := x.hostKeys()
		if err != nil {
			x.err(id, "internal")
			return
		}
		for i := range sessions {
			s := &sessions[i]
			if !hosted[conversation(s.Key)] {
				rows = append(rows, historyRow{M: "local", Key: s.Key, Kind: s.Kind, FirstSeenAt: s.At, LastSeenAt: s.At, Open: true, file: s, Continue: x.continuing(s.Kind)})
			}
		}
		short = boxes.HomeShort(x.s.Files.Home())
	}
	rows = x.pick(req, rows, live, cursor, limit+1, short)
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		encoded, _ := json.Marshal(historyCursor{At: &last.LastSeenAt, Machine: last.M, Key: last.Key, Term: last.Term})
		next = string(encoded)
	}
	for i := range rows {
		if here(rows[i].M) {
			rows[i].Cwd = short(rows[i].Cwd)
		}
	}
	out := []historyRow{}
	x.reply(id, map[string]any{"t": "history.page", "rows": append(out, rows...), "next": next}, 2)
}

// hostTables says whether the hub has records of boxes at all.
func (x *connection) hostTables() (bool, error) {
	var n int
	err := x.s.Store.DB.QueryRowContext(x.ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='box_drivers'").Scan(&n)
	return n > 0, err
}

// hostSessions is the conversation keys of the host's agents, which aren't this
// computer's to list, shown as theirs or not. None says a stretch.
const hostSessions = "SELECT d.harness||'/'||d.session " + boxes.HostConversations

// hostKeys is hostSessions, for the files.
func (x *connection) hostKeys() (map[string]bool, error) {
	out := map[string]bool{}
	if ok, err := x.hostTables(); err != nil || !ok {
		return out, err
	}
	rows, err := x.s.Store.DB.QueryContext(x.ctx, hostSessions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out[key] = true
	}
	return out, rows.Err()
}

// hostRows is the host agents' conversations. They are the hub's to show from
// its records, whether the agent still runs or not.
func (x *connection) hostRows() (out []historyRow, err error) {
	if ok, err := x.hostTables(); err != nil || !ok {
		return nil, err
	}
	live := map[string]bool{}
	for _, a := range x.s.State.All() {
		if a.M == "box:"+launch.HostID && !a.Driver.Ended() {
			live[a.Term] = true
		}
	}
	// A resumed session has a driver for each agent that had it; the latest tells.
	rows, err := x.s.Store.DB.QueryContext(x.ctx, `SELECT d.agent,d.harness,d.session,`+boxes.ShownName+`,coalesce(s.folder,''),
		coalesce((SELECT i.first_seen_at FROM box_instances i WHERE (i.box,i.instance)=(s.box,s.instance)),0) AS at
		`+boxes.HostConversations+` ORDER BY at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var agent, harness, session, name, folder string
		var at int64
		if err := rows.Scan(&agent, &harness, &session, &name, &folder, &at); err != nil {
			return nil, err
		}
		key := harness + "/" + session
		if seen[key] {
			continue
		}
		seen[key] = true
		r := historyRow{M: "box:" + launch.HostID, Key: key, Kind: harness, Term: agent, Label: name, Cwd: folder,
			FirstSeenAt: at, LastSeenAt: at, Live: live[agent], Open: true}
		out = append(out, r)
	}
	return out, rows.Err()
}

// agentRows adds the conversations of other boxes, and removed agents even
// without a conversation. Opening a box conversation uses this same registry.
func (x *connection) agentRows(hosts []historyRow) (out []historyRow) {
	had := map[string]bool{}
	for _, r := range hosts {
		had[r.M+" "+r.Key] = true
	}
	for _, a := range x.s.State.All() {
		if !a.Removed && (here(a.M) || a.Conv == nil) {
			continue
		}
		at := max(a.Since, a.Driver.StartedAt)
		r := historyRow{M: a.M, Kind: a.Kind, Term: a.Term, Label: a.Name, Cwd: a.Cwd, FirstSeenAt: a.Driver.StartedAt, LastSeenAt: at, Live: !a.Driver.Ended()}
		if !r.Live {
			r.EndedAt = &at
		}
		if a.Conv != nil {
			r.Key, r.Open = a.Conv.Key, true
		}
		if x.s.Files != nil && here(a.M) && (a.Cwd == "~" || strings.HasPrefix(a.Cwd, "~/")) {
			r.Cwd = x.s.Files.Home() + a.Cwd[1:] // as other rows of this computer have it, for pick
		}
		if r.Key == "" || !had[r.M+" "+r.Key] {
			had[r.M+" "+r.Key] = true
			out = append(out, r)
		}
	}
	return out
}

// clearedRows are the conversations that agents of boxes left behind at a /clear.
// Host's are files of this computer, which History lists as such.
func (x *connection) clearedRows(listed []historyRow) (out []historyRow, err error) {
	if ok, err := x.hostTables(); err != nil || !ok {
		return nil, err
	}
	past, err := boxes.Cleared(x.ctx, x.s.Store)
	if err != nil {
		return nil, err
	}
	had := map[string]bool{}
	for _, r := range listed {
		had[r.M+" "+r.Key] = true
	}
	agents := x.s.State.All()
	for _, p := range past {
		m, key := "box:"+p.Box, "claude/"+p.Session
		i := slices.IndexFunc(agents, func(a hub.Agent) bool { return a.M == m && a.Box != nil && a.Box.Agent == p.Agent })
		if i < 0 || had[m+" "+key] || !p.Said {
			continue
		}
		had[m+" "+key] = true
		out = append(out, historyRow{M: m, Key: key, Kind: "claude", Label: cmp.Or(p.Words, "Earlier conversation of "+cmp.Or(agents[i].Name, agents[i].Term)),
			Cwd: agents[i].Cwd, FirstSeenAt: p.At, LastSeenAt: p.At, EndedAt: &p.At, Open: true})
	}
	return out, nil
}

// written dates host rows by their files, and gives them the files to take a
// title from.
func written(hosts []historyRow, sessions []history.Session) {
	at := map[string]*history.Session{}
	for i := range sessions {
		at[conversation(sessions[i].Key)] = &sessions[i]
	}
	for i := range hosts {
		r := &hosts[i]
		if !here(r.M) {
			continue
		}
		if f := at[r.Key]; f != nil {
			r.LastSeenAt, r.file = f.At, f
		}
		if !r.Live {
			ended := r.LastSeenAt
			r.EndedAt = &ended
		}
	}
}

// continuing is whether and where a conversation of this computer's that no
// agent has can go on: only Claude Code's, on the host.
func (x *connection) continuing(kind string) *historyContinue {
	if kind != "claude" {
		return nil
	}
	if _, on := x.s.State.ListedBox(launch.HostID); on {
		return &historyContinue{Box: launch.HostID}
	}
	return &historyContinue{Why: "host_off"}
}

// here says that a row's folder is one of this computer's: its own, or a host
// agent's.
func here(m string) bool { return m == "local" || m == "box:"+launch.HostID }

// conversation is a key without the stretch a rewound Codex session is in.
func conversation(key string) string {
	key, _, _ = strings.Cut(key, "_")
	return key
}

// pick filters rows as req asks and gives the first n of them, reading the start
// of no more files than it takes. A search reads those of the latest
// searchedFiles rows only.
func (x *connection) pick(req map[string]json.RawMessage, rows []historyRow, live *bool, cursor historyCursor, n int, short func(string) string) (out []historyRow) {
	const searchedFiles = 500
	m, kind, q := get[string](req, "m"), get[string](req, "kind"), strings.ToLower(get[string](req, "q"))
	openOnly := get[bool](req, "open")
	slices.SortFunc(rows, after)
	read := 0
	for _, r := range rows {
		if len(out) == n {
			break
		}
		if m != "" && r.M != m || kind != "" && r.Kind != kind || live != nil && r.Live != *live || openOnly && !r.Open ||
			cursor.At != nil && after(r, historyRow{M: cursor.Machine, Key: cursor.Key, Term: cursor.Term, LastSeenAt: *cursor.At}) <= 0 {
			continue
		}
		matches := func() bool {
			// A folder is found as it is shown, and by its full path.
			return q == "" || slices.ContainsFunc([]string{r.Title, r.Label, r.Cwd, short(r.Cwd), r.Key}, func(s string) bool { return strings.Contains(strings.ToLower(s), q) })
		}
		// A host agent's row stands without a title of its own; a file's doesn't.
		known := r.Title != "" || r.Label != ""
		if r.file != nil && (!known || r.Cwd == "") && (q == "" || matches() || read < searchedFiles) {
			read++
			head, ok := x.s.Files.Head(*r.file)
			if !ok && !known && r.M == "local" {
				continue
			}
			r.Title, r.Cwd = cmp.Or(r.Title, head.Title), cmp.Or(r.Cwd, head.Cwd)
		} else if r.file != nil && !known && r.M == "local" {
			continue
		}
		if matches() {
			out = append(out, r)
		}
	}
	return out
}
