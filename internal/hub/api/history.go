package api

// History: what the hub has seen run, and, for this computer and its host
// agents, what it can read though it never saw it in a terminal (api.md §2.10).
// Nothing here is written.

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/box/launch"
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

	file      *history.Session // whose start is still to be read for title and folder
	unsighted bool             // known from its file only, so it is listed only with a title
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

// historyQuery reads the sightings that req asks for. where narrows them
// further; it is the hub's own SQL.
func historyQuery(req map[string]json.RawMessage, where ...string) (string, []any, int, error) {
	limit := get[int](req, "limit")
	if limit <= 0 {
		limit = 50
	}
	limit = min(50, limit)
	query := `SELECT machine,conv_key,kind,terminal,COALESCE(title,''),COALESCE(label,''),COALESCE(cwd,''),first_seen_at,last_seen_at,ended_at FROM sightings WHERE 1=1`
	args := []any{}
	for wire, col := range map[string]string{"m": "machine", "kind": "kind"} {
		if v := get[string](req, wire); v != "" {
			query += " AND " + col + "=?"
			args = append(args, v)
		}
	}
	if raw, ok := req["live"]; ok {
		var live bool
		if json.Unmarshal(raw, &live) != nil {
			return "", nil, 0, errBadHistoryQuery
		}
		if live {
			query += " AND ended_at IS NULL"
		} else {
			query += " AND ended_at IS NOT NULL"
		}
	}
	if q := get[string](req, "q"); q != "" {
		query += " AND (title LIKE ? OR label LIKE ? OR cwd LIKE ? OR conv_key LIKE ?)"
		for i := 0; i < 4; i++ {
			args = append(args, "%"+q+"%")
		}
	}
	if raw, ok := req["before"]; ok {
		var before *string
		if json.Unmarshal(raw, &before) != nil || before == nil {
			return "", nil, 0, errBadHistoryQuery
		}
		if *before != "" {
			var cursor historyCursor
			if json.Unmarshal([]byte(*before), &cursor) != nil || cursor.At == nil || cursor.Machine == "" || cursor.Key == "" && cursor.Term == "" {
				return "", nil, 0, errBadHistoryQuery
			}
			// Keep the outer timestamp bound so SQLite seeks to the cursor.
			query += " AND last_seen_at<=? AND (last_seen_at<? OR (last_seen_at=? AND (machine,conv_key)>(?,?)))"
			args = append(args, *cursor.At, *cursor.At, *cursor.At, cursor.Machine, cursor.Key)
		}
	}
	for _, w := range where {
		query += " AND " + w
	}
	query += " ORDER BY last_seen_at DESC,machine,conv_key LIMIT ?"
	args = append(args, limit+1)
	return query, args, limit, nil
}

var errBadHistoryQuery = errors.New("bad history query")

func (x *connection) history(req map[string]json.RawMessage, id string) {
	openOnly := get[bool](req, "open")
	// This computer's rows come from its files as much as from its terminals,
	// with a link or without, so that the list doesn't depend on it.
	files := x.s.Files != nil
	var where []string
	if files {
		where = append(where, "machine<>'local'")
	}
	shown := x.s.Boxes != nil && x.s.Boxes.Off == ""
	if shown && !files {
		// One row for a conversation: the host agent's, unless it also runs in a
		// terminal right now.
		where = append(where, "NOT (machine='local' AND ended_at IS NOT NULL AND "+sessionOf+" IN ("+hostSessions+"))")
	}
	if openOnly {
		machines, err := x.openMachines()
		if err != nil {
			x.err(id, "internal")
			return
		}
		where = append(where, "machine IN ("+machines+")")
	}
	query, args, limit, err := historyQuery(req, where...)
	if err != nil {
		x.err(id, "bad_request")
		return
	}
	rows, err := x.sightings(query, args)
	if err != nil {
		x.err(id, "internal")
		return
	}
	for i := range rows {
		_, rows[i].Open = x.s.transcripts(rows[i].M)
	}
	var hosts []historyRow
	if shown {
		if hosts, err = x.hostRows(); err == nil {
			hosts = append(hosts, x.removedRows(hosts)...)
		}
	}
	if err != nil {
		x.err(id, "internal")
		return
	}
	// Looking through the folders is most of the cost: only for rows that need it.
	var sessions []history.Session
	if files {
		sessions = x.s.Files.Sessions()
		written(hosts, sessions)
	}
	// Without a link nothing says that a terminal still runs anything.
	_, linked := x.s.Coords.Get("local")
	if shown && linked {
		if hosts, err = x.notLive(hosts); err != nil {
			x.err(id, "internal")
			return
		}
	}
	others := hosts
	if files {
		local, err := x.localRows(sessions)
		if err != nil {
			x.err(id, "internal")
			return
		}
		others = append(others, local...)
	}
	// This computer's folders are shown as an agent's are. Other machines'
	// homes aren't known.
	short := func(path string) string { return path }
	if files {
		short = boxes.HomeShort(x.s.Files.Home())
	}
	rows = append(rows, x.pick(req, others, openOnly, limit+1, short)...)
	slices.SortFunc(rows, after)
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

func (x *connection) sightings(query string, args []any) (out []historyRow, err error) {
	rows, err := x.s.Store.DB.QueryContext(x.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r historyRow
		if err := rows.Scan(&r.M, &r.Key, &r.Kind, &r.Term, &r.Title, &r.Label, &r.Cwd, &r.FirstSeenAt, &r.LastSeenAt, &r.EndedAt); err != nil {
			return nil, err
		}
		r.Live = r.EndedAt == nil
		out = append(out, r)
	}
	return out, rows.Err()
}

// openMachines is, as a SQL list, those of the sightings whose conversations can
// be read now.
func (x *connection) openMachines() (string, error) {
	rows, err := x.s.Store.DB.QueryContext(x.ctx, "SELECT DISTINCT machine FROM sightings")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	out := []string{"''"}
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return "", err
		}
		if _, ok := x.s.transcripts(m); ok {
			out = append(out, "'"+strings.ReplaceAll(m, "'", "''")+"'")
		}
	}
	return strings.Join(out, ","), rows.Err()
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

// sessionOf is conversation(conv_key), as SQL.
const sessionOf = "substr(conv_key,1,instr(conv_key||'_','_')-1)"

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
// its records, whether the agent still runs or not; other boxes' stay theirs.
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

// removedRows is the agents that the user removed from the list, but for those that hosts has. One
// that never had a conversation has no key.
func (x *connection) removedRows(hosts []historyRow) (out []historyRow) {
	had := map[string]bool{}
	for _, r := range hosts {
		had[r.M+" "+r.Key] = true
	}
	for _, a := range x.s.State.All() {
		if !a.Removed {
			continue
		}
		at := max(a.Since, a.Driver.StartedAt)
		r := historyRow{M: a.M, Kind: a.Kind, Term: a.Term, Label: a.Name, Cwd: a.Cwd, FirstSeenAt: a.Driver.StartedAt, LastSeenAt: at, EndedAt: &at}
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

// notLive is the host rows without those a terminal runs right now, which have
// their row already.
func (x *connection) notLive(hosts []historyRow) ([]historyRow, error) {
	rows, err := x.s.Store.DB.QueryContext(x.ctx, "SELECT conv_key FROM sightings WHERE machine='local' AND ended_at IS NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	live := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		live[conversation(key)] = true
	}
	return slices.DeleteFunc(hosts, func(r historyRow) bool { return live[r.Key] }), rows.Err()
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
		if f := at[r.Key]; f != nil {
			r.LastSeenAt, r.file = f.At, f
		}
		if !r.Live {
			ended := r.LastSeenAt
			r.EndedAt = &ended
		}
	}
}

// localRows is this computer's rows: what was sighted in a terminal and what the
// files hold, one for each conversation. What a link says of one wins.
func (x *connection) localRows(sessions []history.Session) ([]historyRow, error) {
	hosted, err := x.hostKeys()
	if err != nil {
		return nil, err
	}
	sighted, err := x.sightings(`SELECT machine,conv_key,kind,terminal,COALESCE(title,''),COALESCE(label,''),COALESCE(cwd,''),first_seen_at,last_seen_at,ended_at FROM sightings WHERE machine=?`, []any{"local"})
	if err != nil {
		return nil, err
	}
	_, linked := x.s.Coords.Get("local")
	// The host agents' rows stand for theirs, when they're shown, but for one
	// that a terminal runs now.
	if x.s.Boxes != nil && x.s.Boxes.Off == "" {
		sighted = slices.DeleteFunc(sighted, func(r historyRow) bool { return hosted[conversation(r.Key)] && !(r.Live && linked) })
	}
	// A Codex session is sighted once for each stretch it was rewound to: the
	// one that runs, or the latest, stands for all of them.
	slices.SortFunc(sighted, func(a, b historyRow) int {
		if a.Live != b.Live {
			if a.Live {
				return -1
			}
			return 1
		}
		return after(a, b)
	})
	at := map[string]int{}
	var out []historyRow
	for _, r := range sighted {
		if _, ok := at[conversation(r.Key)]; ok {
			continue
		}
		at[conversation(r.Key)] = len(out)
		// Without the link, nothing says that its terminal is still there.
		r.Open, r.Live = linked, r.Live && linked
		out = append(out, r)
	}
	for i := range sessions {
		s := &sessions[i]
		if j, ok := at[conversation(s.Key)]; ok {
			out[j].Open, out[j].file = true, s
			out[j].LastSeenAt = max(out[j].LastSeenAt, s.At)
			if !hosted[conversation(s.Key)] && !out[j].Live {
				out[j].Continue = x.continuing(s.Kind)
			}
		} else if !hosted[conversation(s.Key)] {
			out = append(out, historyRow{M: "local", Key: s.Key, Kind: s.Kind, FirstSeenAt: s.At, LastSeenAt: s.At, Open: true, file: s, unsighted: true,
				Continue: x.continuing(s.Kind)})
		}
	}
	return out, nil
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
func (x *connection) pick(req map[string]json.RawMessage, rows []historyRow, openOnly bool, n int, short func(string) string) (out []historyRow) {
	const searchedFiles = 500
	m, kind, q := get[string](req, "m"), get[string](req, "kind"), strings.ToLower(get[string](req, "q"))
	var live *bool
	if raw, ok := req["live"]; ok {
		json.Unmarshal(raw, &live) // historyQuery has refused what isn't a bool
	}
	var cursor historyCursor
	json.Unmarshal([]byte(get[string](req, "before")), &cursor) // and a bad cursor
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
			if !ok && !known && r.unsighted {
				continue
			}
			r.Title, r.Cwd = cmp.Or(r.Title, head.Title), cmp.Or(r.Cwd, head.Cwd)
		} else if r.file != nil && !known && r.unsighted {
			continue
		}
		if matches() {
			out = append(out, r)
		}
	}
	return out
}
