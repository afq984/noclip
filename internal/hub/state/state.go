// Package state owns the in-memory registry and process-scoped agents journal.
package state

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// maxDelta is the most bytes of one agents.delta, half of what closes the socket,
// and maxOwed of the deltas queued at once (api.md §2.9).
const maxDelta, maxOwed = 64 << 10, 1 << 20

type Delta struct {
	T                string                `json:"t"`
	Epoch            string                `json:"epoch"`
	V                int64                 `json:"v"`
	Upsert           []hub.Agent           `json:"upsert"`
	Remove           []Removed             `json:"remove"`
	Machines         []hub.Machine         `json:"machines,omitempty"`
	ApprovalDefaults []hub.ApprovalDefault `json:"approvalDefaults,omitempty"`
	BoxRemove        []string              `json:"boxRemove,omitempty"`
	BoxUpsert        []hub.Box             `json:"boxUpsert,omitempty"` // published alone
	Lines            []Line                `json:"lines,omitempty"`     // published alone
	size             int                   // encoded
}

func (d Delta) MarshalJSON() ([]byte, error) {
	type wireDelta Delta
	if d.Upsert == nil {
		d.Upsert = []hub.Agent{}
	}
	if d.Remove == nil {
		d.Remove = []Removed{}
	}
	return json.Marshal(wireDelta(d))
}

type Removed struct {
	M    string `json:"m"`
	Term string `json:"term"`
	At   int64  `json:"at"`
}
type Snapshot struct {
	T                string                `json:"t"`
	Epoch            string                `json:"epoch"`
	V                int64                 `json:"v"`
	Agents           []hub.Agent           `json:"agents"`
	Machines         []hub.Machine         `json:"machines"`
	ApprovalDefaults []hub.ApprovalDefault `json:"approvalDefaults,omitempty"`
	Boxes            []hub.Box             `json:"boxes,omitempty"`
	More             bool                  `json:"more,omitempty"` // further pages follow
}
type managerAbsence struct {
	since time.Time
	away  bool
}

type Registry struct {
	screenSubject          map[string]*coordapi.ApprovalMatch
	exact                  map[string]*exactEpisode
	screen                 map[string]*hub.Dialog
	rawStatus              map[string]string
	absent                 map[string]time.Time
	managerAbsent          map[string]managerAbsence
	lastMetadata           map[string]time.Time
	pending                map[string]bool
	LockLane               func(string, string) func()
	ExactGone              func(string)
	CheckScreen            func(hub.AgentRef, string)
	IgnoreApprovalSettings bool
	mu                     sync.Mutex
	Store                  *store.Store
	Epoch                  string
	v                      int64
	agents                 map[string]hub.Agent
	machines               map[string]hub.Machine
	boxes                  []hub.Box // in ID order
	ready                  map[string]bool
	journal                []Delta
	subs                   map[chan struct{}]bool
	lines                  lines // what box agents are doing
	others                 others
	left                   map[string]*hub.LeftRunning // by agent; under mu
	recalled               map[string]recalled
}

func New(s *store.Store) *Registry {
	return &Registry{screenSubject: map[string]*coordapi.ApprovalMatch{}, exact: map[string]*exactEpisode{}, screen: map[string]*hub.Dialog{}, rawStatus: map[string]string{}, absent: map[string]time.Time{}, managerAbsent: map[string]managerAbsence{}, lastMetadata: map[string]time.Time{}, pending: map[string]bool{}, Store: s, Epoch: hub.ID("e_", 16), agents: map[string]hub.Agent{}, machines: map[string]hub.Machine{}, ready: map[string]bool{}, subs: map[chan struct{}]bool{}, recalled: map[string]recalled{}, lines: lines{every: lineEvery, of: map[string]activity{}, fresh: map[string]bool{}}}
}
func key(m, t string) string { return m + "\x00" + t }
func (r *Registry) publish(d Delta) {
	for i, a := range d.Upsert {
		d.Upsert[i] = chatLine(a)
	}
	r.v++
	d.T = "agents.delta"
	d.Epoch = r.Epoch
	d.V = r.v
	d.size = encodedSize(d)
	r.journal = append(r.journal, d)
	if len(r.journal) > 1024 {
		r.journal = r.journal[1:]
	}
	for c := range r.subs {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}
func (r *Registry) Subscribe() (chan struct{}, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := make(chan struct{}, 1)
	r.subs[c] = true
	return c, func() { r.mu.Lock(); delete(r.subs, c); r.mu.Unlock() }
}
func (r *Registry) Get(m, t string) (hub.Agent, bool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.agents[key(m, t)]
	return a, ok, r.ready[m]
}
func (r *Registry) All() []hub.Agent { r.mu.Lock(); defer r.mu.Unlock(); return r.all() }
func (r *Registry) all() []hub.Agent {
	out := make([]hub.Agent, 0, len(r.agents))
	for _, a := range r.agents {
		out = append(out, chatLine(a))
	}
	sort.Slice(out, func(i, j int) bool { return key(out[i].M, out[i].Term) < key(out[j].M, out[j].Term) })
	return out
}
func (r *Registry) Machine(m hub.Machine) {
	r.mu.Lock()
	defer r.mu.Unlock()
	old := r.machines[m.M]
	if old.State == m.State && old.Label == m.Label {
		return
	}
	if m.Since == 0 {
		m.Since = time.Now().UnixMilli()
	}
	r.machines[m.M] = m
	if m.State != "up" {
		r.ready[m.M] = false
		for k := range r.absent {
			if strings.HasPrefix(k, m.M+"\x00") {
				delete(r.absent, k)
			}
		}
		for k, absence := range r.managerAbsent {
			if !absence.away && strings.HasPrefix(k, m.M+"\x00") {
				delete(r.managerAbsent, k)
			}
		}
	}
	changed := []hub.Agent{}
	for k, a := range r.agents {
		if a.M == m.M {
			a.Stale = m.State != "up"
			if a.Stale {
				a.Chat = nil
			}
			r.agents[k] = a
			changed = append(changed, a)
		}
	}
	r.publish(Delta{Machines: []hub.Machine{m}, Upsert: changed})
}
func (r *Registry) Ready(m string) bool { r.mu.Lock(); defer r.mu.Unlock(); return r.ready[m] }

func (r *Registry) RecheckMachine(machine string) {
	if r.CheckScreen == nil {
		return
	}
	r.mu.Lock()
	checks := make(map[hub.AgentRef]string)
	for k, ep := range r.exact {
		a := r.agents[k]
		if a.M == machine && (ep.state == "unknown" || ep.released() || ep.answeredAt != 0) {
			checks[hub.AgentRef{M: a.M, Term: a.Term}] = ep.id
		}
	}
	r.mu.Unlock()
	for ref, id := range checks {
		r.CheckScreen(ref, id)
	}
}

// Catchup is what an app at (epoch, v) lacks: the deltas since, or the list,
// which goes in pages, where the journal doesn't reach back that far, a delta is
// too big to send or they are too much to queue at once.
func (r *Registry) Catchup(epoch string, v int64) []any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.catchup(epoch, v)
}

// Resume is Catchup for an app that comes back and says where it got to: it gets
// the list, too, where that is smaller than the deltas it is owed.
func (r *Registry) Resume(epoch string, v int64) []any {
	r.mu.Lock()
	defer r.mu.Unlock()
	out, owed := r.catchup(epoch, v), 0
	for _, m := range out {
		if d, ok := m.(Delta); ok {
			owed += d.size
		}
	}
	if owed > maxDelta { // below that the list isn't worth measuring
		if s := r.snapshot(); owed > encodedSize(s) {
			return []any{s}
		}
	}
	return out
}
func (r *Registry) catchup(epoch string, v int64) []any {
	out := []any{}
	r.expireAnswered()
	r.flushMetadata()
	if epoch == r.Epoch && v >= 0 && v <= r.v && (v == r.v || (len(r.journal) > 0 && v >= r.journal[0].V-1)) {
		owed, fits := 0, true
		for _, d := range r.journal {
			if d.V > v {
				out = append(out, d)
				owed, fits = owed+d.size, fits && d.size <= maxDelta
			}
		}
		if fits && owed <= maxOwed {
			return out
		}
	}
	return []any{r.snapshot()}
}
func encodedSize(v any) int { b, _ := json.Marshal(v); return len(b) }
func (r *Registry) snapshot() Snapshot {
	ms := make([]hub.Machine, 0, len(r.machines))
	for _, m := range r.machines {
		ms = append(ms, m)
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].M < ms[j].M })
	defaults, _ := approvalDefaults(context.Background(), r.Store.DB)
	return Snapshot{
		T: "agents.snapshot", Epoch: r.Epoch, V: r.v, Agents: r.all(), Machines: ms,
		ApprovalDefaults: defaults, Boxes: slices.Clone(r.boxes),
	}
}

// ListedBox is a box as the app was last told of it.
func (r *Registry) ListedBox(id string) (hub.Box, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := r.boxAt(id)
	if i < 0 {
		return hub.Box{}, false
	}
	return r.boxes[i], true
}

func (r *Registry) boxAt(id string) int {
	return slices.IndexFunc(r.boxes, func(b hub.Box) bool { return b.Box == id })
}

// Box records a box as the app should now see it, and publishes a change. Boxes
// are listed oldest first, and by ID where two are as old (api.md §2.9).
func (r *Registry) Box(b hub.Box) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := r.boxAt(b.Box)
	if b.Phase == "removed" {
		if i >= 0 {
			r.boxes = slices.Delete(r.boxes, i, i+1)
			r.publish(Delta{BoxRemove: []string{b.Box}})
		}
		return
	}
	if i < 0 {
		i, _ = slices.BinarySearchFunc(r.boxes, b, func(x, y hub.Box) int {
			return cmp.Or(cmp.Compare(x.Created, y.Created), strings.Compare(x.Box, y.Box))
		})
		r.boxes = slices.Insert(r.boxes, i, b)
	} else if reflect.DeepEqual(r.boxes[i], b) {
		return
	}
	r.boxes[i] = b
	d := Delta{BoxUpsert: []hub.Box{b}}
	if b.Phase == "deleting" {
		r.boxAgents(b.Box, nil, d)
		return
	}
	for k, a := range r.agents {
		// Only a reading of the agents themselves shows that one is watched again.
		if a.M != "box:"+b.Box || !unseen(a, b) {
			continue
		}
		r.lines.stop(k) // what it does from here on isn't read
		if !a.Stale {
			a.Stale, a.AsOf = true, time.Now().UnixMilli() // the last contact
			a.Line2 = r.lines.line(k, a.Status)
			r.agents[k] = a
			d.Upsert = append(d.Upsert, a)
		}
	}
	r.publish(d)
}

// unseen reports whether the agent may be doing what the hub can't see, as one
// can in a box that isn't running and open. An ended one never is, so it isn't
// sent again each time its box is lost or found.
func unseen(a hub.Agent, b hub.Box) bool {
	return !a.Driver.Ended() && (b.Router != "" || b.Phase != "running" || b.Reason == "closed")
}

// BoxAgents records box's agents, all of them, as the app should now see them,
// and publishes what changed. The box has to be told first.
func (r *Registry) BoxAgents(box string, agents []hub.Agent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := r.boxAt(box)
	if i < 0 || r.boxes[i].Phase == "deleting" {
		return
	}
	r.boxAgents(box, agents, Delta{})
}

func (r *Registry) boxAgents(box string, agents []hub.Agent, d Delta) {
	i := r.boxAt(box)
	m, listed := "box:"+box, map[string]bool{}
	for _, a := range agents {
		a.Stale = a.Stale || unseen(a, r.boxes[i]) // a.Stale: its records couldn't be read
		listed[a.Term] = true
		k := key(m, a.Term)
		r.lines.settle(k, a)
		a.Elsewhere = r.others.of(k, a)
		a.Left = r.left[k]
		r.date(k, &a)
		// A new line alone doesn't send the agent: it goes with the others'.
		old, ok := r.agents[k]
		if ok && old.Conv != nil && a.Conv != nil && old.Conv.Key != a.Conv.Key {
			r.lines.forget(k) // it's of the conversation before
		}
		if a.Line2 = old.Line2; !ok || !reflect.DeepEqual(old, a) {
			a.Line2 = r.lines.line(k, a.Status)
			r.agents[key(m, a.Term)] = a
			d.Upsert = append(d.Upsert, a)
		}
	}
	for k, a := range r.agents {
		if a.M == m && !listed[a.Term] {
			delete(r.agents, k)
			r.lines.forget(k)
			r.others.set(k, "", nil)
			delete(r.recalled, k)
			d.Remove = append(d.Remove, Removed{M: m, Term: a.Term})
		}
	}
	if len(d.Upsert)+len(d.Remove)+len(d.BoxUpsert) > 0 {
		r.publish(d)
	}
}
func (r *Registry) Observe(ctx context.Context, a hub.Agent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UnixMilli()
	delete(r.absent, key(a.M, a.Term))
	a.Managed = nil
	var bm, bt sql.NullString
	err := r.Store.DB.QueryRowContext(ctx, "SELECT by_machine,by_terminal FROM managed_agents WHERE machine=? AND terminal=?", a.M, a.Term).Scan(&bm, &bt)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil && bm.Valid {
		a.Managed = &hub.Managed{By: &hub.AgentRef{M: bm.String, Term: bt.String},
			Away: r.managerAbsent[key(bm.String, bt.String)].away}
	}
	old, exists := r.agents[key(a.M, a.Term)]
	if exists && old.Status == a.Status {
		a.Since = old.Since
		a.TurnStartedAt = old.TurnStartedAt
		a.SettledAt = old.SettledAt
	} else {
		a.Since = now
		if a.Status == "working" {
			a.TurnStartedAt = now
		} else {
			a.TurnStartedAt = old.TurnStartedAt
		}
		if exists && old.Status == "working" && (a.Status == "idle" || a.Status == "done") {
			a.SettledAt = now
		}
	}
	a.Chat, a.UnreadChat, a.ChatQuestion, a.ChatLine = old.Chat, old.UnreadChat, old.ChatQuestion, old.ChatLine
	a.Approvals, err = r.observeApprovalSettings(ctx, a)
	if err != nil {
		return err
	}
	a.Answered = old.Answered
	a.Queued = old.Queued
	k := key(a.M, a.Term)
	if a.Ask != nil && a.Status == "blocked" {
		r.screenSubject[k] = a.Ask.ApprovalMatch
	} else {
		delete(r.screenSubject, k)
	}
	a = bounded(a)
	a.AsOf = now
	a.Stale = false
	a.Name = a.Label
	if a.Name == "" {
		a.Name = a.Title
	}
	if a.Name == "" {
		a.Name = filepath.Base(a.Cwd)
	}
	r.rawStatus[k] = a.Status
	err = r.Store.Tx(ctx, func(c *sql.Conn) error {
		recordScreen, err := r.observeExact(ctx, c, k, &a, now)
		if err != nil {
			return err
		}
		if recordScreen && a.Status == "blocked" {
			if err := r.recordScreenAsk(ctx, c, k, &a, old.Ask, now); err != nil {
				return err
			}
		} else if recordScreen {
			delete(r.screen, k)
			a.Ask = nil
			if _, e := c.ExecContext(ctx, "UPDATE asks SET closed_at=? WHERE machine=? AND terminal=? AND closed_at IS NULL AND id<>?", now, a.M, a.Term, pendingExactID(r.exact[k])); e != nil {
				return e
			}
		}
		principal := "agent:" + a.M + "/" + a.Term
		p := a.Process
		var key any
		if a.Conv != nil && p.Valid() {
			key = a.Conv.Key
		}
		if _, e := c.ExecContext(ctx, `INSERT INTO chat_observed_conversations VALUES(?,?,?,?,?)
			ON CONFLICT(principal) DO UPDATE SET boot_id=excluded.boot_id,pid=excluded.pid,start=excluded.start,conv_key=excluded.conv_key
			WHERE (boot_id,pid,start,conv_key) IS NOT (excluded.boot_id,excluded.pid,excluded.start,excluded.conv_key)`,
			principal, p.Boot, p.PID, p.Start, key); e != nil {
			return e
		}
		if a.Conv != nil {
			_, e := c.ExecContext(ctx, `INSERT INTO sightings(machine,conv_key,kind,terminal,title,label,cwd,first_seen_at,last_seen_at,settled_at) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(machine,conv_key) DO UPDATE SET terminal=excluded.terminal,title=excluded.title,label=excluded.label,cwd=excluded.cwd,last_seen_at=excluded.last_seen_at,settled_at=COALESCE(excluded.settled_at,sightings.settled_at),ended_at=NULL WHERE excluded.last_seen_at-sightings.last_seen_at>=60000 OR sightings.terminal<>excluded.terminal OR COALESCE(excluded.settled_at,0)>COALESCE(sightings.settled_at,0)`, a.M, a.Conv.Key, a.Kind, a.Term, clip(a.Title, 200), a.Label, a.Cwd, now, now, nullTime(a.SettledAt))
			if e != nil {
				return e
			}
			if key != nil {
				// An observation can race the next process's SessionStart.
				_, e = c.ExecContext(ctx, `UPDATE messages SET chat_conv=? WHERE version>0 AND chat_conv IS NULL
					AND thread IN (SELECT t.id FROM threads t JOIN channel_sessions s ON s.principal=t.owner_of
					  AND (s.boot_id,s.pid,s.start)=(t.owner_boot,t.owner_pid,t.owner_start)
					  WHERE t.owner_of=? AND (t.owner_boot,t.owner_pid,t.owner_start)=(?,?,?))`,
					key, principal, p.Boot, p.PID, p.Start)
				return e
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	r.agents[k] = a
	if r.ready[a.M] && r.machines[a.M].State == "up" {
		delete(r.managerAbsent, k)
	}
	before, _ := json.Marshal(old)
	after, _ := json.Marshal(a)
	if string(before) != string(after) {
		urgent := !exists || old.Status != a.Status || (old.Ask == nil) != (a.Ask == nil)
		if old.Ask != nil && a.Ask != nil {
			urgent = urgent || old.Ask.ID != a.Ask.ID || old.Ask.Hash != a.Ask.Hash || old.Ask.Exact != a.Ask.Exact || old.Ask.Source != a.Ask.Source || old.Ask.State != a.Ask.State
		}
		r.emitAgent(a, urgent)
	}
	return nil
}
func (r *Registry) recordScreenAsk(ctx context.Context, c *sql.Conn, k string, a *hub.Agent, previous *hub.Dialog, now int64) error {
	if a.Ask == nil {
		a.Ask = &hub.Dialog{Kind: "unknown", Options: []hub.Option{}}
	}
	d := *a.Ask
	a.Ask = &d
	var id string
	var opened int64
	e := c.QueryRowContext(ctx, "SELECT id,opened_at FROM asks WHERE machine=? AND terminal=? AND block_seq=? AND dialog_hash=? AND closed_at IS NULL AND spent_by IS NULL", a.M, a.Term, a.StateSeq, a.Ask.Hash).Scan(&id, &opened)
	if e != nil && e != sql.ErrNoRows {
		return e
	}
	if e == sql.ErrNoRows {
		id = hub.ID("dlg_", 10)
		opened = now
	}
	if _, e = c.ExecContext(ctx, "UPDATE asks SET closed_at=? WHERE machine=? AND terminal=? AND closed_at IS NULL AND id<>? AND id<>?", now, a.M, a.Term, id, pendingExactID(r.exact[k])); e != nil {
		return e
	}
	if _, e = c.ExecContext(ctx, "INSERT OR IGNORE INTO asks(id,machine,terminal,conv_key,block_seq,dialog_hash,kind,opened_at,call_id) VALUES(?,?,?,?,?,?,?,?,?)", id, a.M, a.Term, convKey(*a), a.StateSeq, a.Ask.Hash, a.Ask.Kind, opened, a.Ask.CallID); e != nil {
		return e
	}
	a.Ask.ID = id
	a.Ask.OpenedAt = opened
	a.Ask.AsOf = now
	a.Ask.Source = "screen"
	if previous != nil && previous.ID == id && previous.State == "fallback" {
		a.Ask.State, a.Ask.Prev, a.Ask.FallbackCause = previous.State, previous.Prev, previous.FallbackCause
	}
	r.screen[k] = a.Ask
	return nil
}

func convKey(a hub.Agent) any {
	if a.Conv == nil {
		return nil
	}
	return a.Conv.Key
}
func nullTime(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}
func clip(s string, n int) string { r := []rune(s); return string(r[:min(n, len(r))]) }
func (r *Registry) Gone(ctx context.Context, m, t string) error {
	var heldID string
	defer func() {
		if heldID != "" && r.ExactGone != nil {
			r.ExactGone(heldID)
		}
	}()
	if r.LockLane != nil {
		unlock := r.LockLane(m, t)
		defer unlock()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UnixMilli()
	e := r.Store.Tx(ctx, func(c *sql.Conn) error {
		rows, err := c.QueryContext(ctx, "SELECT id FROM sends WHERE machine=? AND terminal=? AND state IN ('accepted','queued') ORDER BY accepted_at,id", m, t)
		if err != nil {
			return err
		}
		var ids []int64
		for rows.Next() {
			var id int64
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, id := range ids {
			v, err := store.Version(ctx, c)
			if err != nil {
				return err
			}
			if _, err = c.ExecContext(ctx, "UPDATE sends SET state='done',outcome='refused',reason='agent_gone',text=NULL,finished_at=?,version=? WHERE id=? AND state IN ('accepted','queued')", now, v, id); err != nil {
				return err
			}
		}
		if _, e := c.ExecContext(ctx, "UPDATE asks SET closed_at=? WHERE machine=? AND terminal=? AND closed_at IS NULL", now, m, t); e != nil {
			return e
		}
		if _, e := c.ExecContext(ctx, "DELETE FROM approval_holds WHERE machine=? AND terminal=?", m, t); e != nil {
			return e
		}
		if _, e := c.ExecContext(ctx, "DELETE FROM chat_observed_conversations WHERE principal=?", "agent:"+m+"/"+t); e != nil {
			return e
		}
		return store.EndSightings(ctx, c, m, t, now)
	})
	if e != nil {
		return e
	}
	r.Store.Checkpoint()
	k := key(m, t)
	if ep := r.exact[k]; ep != nil && ep.until != 0 {
		heldID = ep.id
	}
	delete(r.exact, k)
	delete(r.screen, k)
	delete(r.screenSubject, k)
	delete(r.rawStatus, k)
	delete(r.agents, k)
	delete(r.pending, k)
	delete(r.lastMetadata, k)
	r.publish(Delta{Remove: []Removed{{m, t, now}}})
	return nil
}
func (r *Registry) Snapshot(ctx context.Context, m string, agents []hub.Agent) error {
	present := map[string]bool{}
	for _, a := range agents {
		a.M = m
		present[a.Term] = true
		if e := r.Observe(ctx, a); e != nil {
			return e
		}
	}
	for _, old := range r.All() {
		if old.M == m && !present[old.Term] {
			if e := r.Gone(ctx, m, old.Term); e != nil {
				return e
			}
		}
	}
	r.mu.Lock()
	r.ready[m] = true
	if r.machines[m].State == "up" {
		for term := range present {
			delete(r.managerAbsent, key(m, term))
		}
	}
	for c := range r.subs {
		select {
		case c <- struct{}{}:
		default:
		}
	}
	r.mu.Unlock()
	return nil
}
func (r *Registry) Machines() []hub.Machine {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []hub.Machine{}
	for _, m := range r.machines {
		out = append(out, m)
	}
	return out
}

func (r *Registry) SetQueued(m, t string, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key(m, t)
	a, ok := r.agents[k]
	if !ok || a.Queued == n {
		return
	}
	a.Queued = n
	r.agents[k] = a
	r.publish(Delta{Upsert: []hub.Agent{a}})
}
func (r *Registry) Answered(m, t, dialog, by, label string, typed ...bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key(m, t)
	a, ok := r.agents[k]
	if !ok {
		return
	}
	isTyped := len(typed) > 0 && typed[0]
	if isTyped {
		label = ""
	}
	a.Answered = &hub.Answered{Typed: isTyped, Dialog: dialog, By: by, Label: label, At: time.Now().UnixMilli()}
	r.agents[k] = a
	r.publish(Delta{Upsert: []hub.Agent{a}})
}
func (r *Registry) expireAnswered() {
	for k, a := range r.agents {
		if a.Answered != nil && time.Since(time.UnixMilli(a.Answered.At)) >= 10*time.Minute {
			a.Answered = nil
			r.agents[k] = a
			r.publish(Delta{Upsert: []hub.Agent{a}})
		}
	}
}

// clipDialog counts the ellipsis within the character limit. Even the smallest
// preview keeps a visible marker instead of silently dropping the field.
func clipDialog(s string, n int) string {
	runes := []rune(s)
	n = max(1, n)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n-1]) + "…"
}

func bounded(a hub.Agent) hub.Agent {
	harness := hub.HarnessFor(a.Kind)
	a.HarnessName, a.Capabilities = harness.Name, harness.Caps
	a.Label = clip(a.Label, 200)
	a.Title = clip(a.Title, 200)
	a.Name = clip(a.Name, 200)
	a.Cwd = clip(a.Cwd, 1024)
	var line struct {
		Text string `json:"text"`
		Src  string `json:"src"`
	}
	if len(a.Line2) > 0 {
		if json.Unmarshal(a.Line2, &line) == nil {
			line.Text = clip(line.Text, 120)
			if line.Src != "dialog" && line.Src != "reply" {
				line.Src = "step"
			}
			a.Line2, _ = json.Marshal(line)
		} else {
			a.Line2 = nil
		}
	}
	if a.Ask != nil {
		d := *a.Ask
		if d.Kind == "permission" {
			d.Badge = harness.PermissionBadge(d.Tool)
		}
		d.Title = clipDialog(d.Title, 200)
		d.Subject = clipDialog(d.Subject, 1024)
		for len(d.Subject) > 1024 {
			d.Subject = clipDialog(d.Subject, len([]rune(d.Subject))/2)
		}
		d.Question = clipDialog(d.Question, 1024)
		d.Options = append([]hub.Option{}, d.Options[:min(12, len(d.Options))]...)

		crop := func(o *hub.Option, hint bool, n int) {
			value := &o.Label
			if hint {
				value = &o.Hint
			}
			cropped := clipDialog(*value, n)
			if cropped != *value {
				o.Clipped = true
			}
			*value = cropped
		}
		for i := range d.Options {
			crop(&d.Options[i], false, 200)
			crop(&d.Options[i], true, 200)
		}
		for {
			b, _ := json.Marshal(d)
			// Reserve the episode id and timestamps added after bounding.
			if len(b) <= (3<<10)-128 {
				break
			}
			hints := false
			for j := range d.Options {
				if len([]rune(d.Options[j].Hint)) > 1 {
					hints = true
					crop(&d.Options[j], true, len([]rune(d.Options[j].Hint))/2)
				}
			}
			if hints {
				continue
			}
			// Keep the question intact until hints, subject and title have
			// each reached their smallest visible preview.
			prose := false
			for _, field := range []*string{&d.Subject, &d.Title, &d.Question} {
				if len([]rune(*field)) > 1 {
					*field = clipDialog(*field, len([]rune(*field))/2)
					prose = true
					break
				}
			}
			if prose {
				continue
			}
			// Labels are the final resort and must remain visible. Stop once
			// no field can shrink further, rather than cycling on ellipses.
			labels := false
			for j := range d.Options {
				if len([]rune(d.Options[j].Label)) > 1 {
					crop(&d.Options[j], false, len([]rune(d.Options[j].Label))/2)
					labels = true
				}
			}
			if !labels {
				break
			}
		}
		a.Ask = &d
	}
	return a
}

func (r *Registry) emitAgent(a hub.Agent, urgent bool) {
	k := key(a.M, a.Term)
	if urgent || time.Since(r.lastMetadata[k]) >= time.Second {
		delete(r.pending, k)
		r.lastMetadata[k] = time.Now()
		r.publish(Delta{Upsert: []hub.Agent{a}})
	} else {
		r.pending[k] = true
	}
}
func (r *Registry) flushMetadata() {
	for k := range r.pending {
		if time.Since(r.lastMetadata[k]) >= time.Second {
			delete(r.pending, k)
			if a, ok := r.agents[k]; ok {
				r.emitAgent(a, false)
			}
		}
	}
}

// Resolve accepts a terminal id directly, or resolves a pane in the latest snapshot.
func (r *Registry) Resolve(m, target string) (hub.AgentRef, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m == "" || target == "" {
		return hub.AgentRef{}, errors.New("bad_request")
	}
	for _, a := range r.agents {
		if a.M == m && (a.Term == target || a.Pane == target) {
			return hub.AgentRef{M: m, Term: a.Term}, nil
		}
	}
	if strings.Contains(target, ":") {
		return hub.AgentRef{}, errors.New("not_found")
	}
	return hub.AgentRef{M: m, Term: target}, nil
}

func (r *Registry) Manage(ctx context.Context, ref hub.AgentRef, managed bool, by *hub.AgentRef) error {
	if ref.M == "" || ref.Term == "" || by != nil && (!managed || by.M == "" || by.Term == "") {
		return errors.New("bad_request")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var mark *hub.Managed
	if managed {
		if by == nil {
			return errors.New("manager_required")
		}
		manager := *by
		if ref.M != manager.M {
			return errors.New("other_machine")
		}
		if ref == manager {
			return errors.New("self")
		}
		if a, ok := r.agents[key(manager.M, manager.Term)]; !ok || a.Stale || !r.ready[manager.M] {
			return errors.New("unknown_manager")
		}
		// Follow stored links, including links through agents that are away.
		// UNION also terminates if a legacy chain already contains a loop.
		var cycle bool
		if err := r.Store.DB.QueryRowContext(ctx, `WITH RECURSIVE chain(m,t) AS (
			SELECT ?,?
			UNION
			SELECT a.by_machine,a.by_terminal FROM managed_agents a JOIN chain c
				ON a.machine=c.m AND a.terminal=c.t WHERE a.by_machine IS NOT NULL
		) SELECT EXISTS(SELECT 1 FROM chain WHERE m=? AND t=?)`,
			manager.M, manager.Term, ref.M, ref.Term).Scan(&cycle); err != nil {
			return err
		}
		if cycle {
			return errors.New("cycle")
		}
		if _, err := r.Store.DB.ExecContext(ctx, `INSERT INTO managed_agents(machine,terminal,by_machine,by_terminal,since) VALUES(?,?,?,?,?) ON CONFLICT(machine,terminal) DO UPDATE SET by_machine=excluded.by_machine,by_terminal=excluded.by_terminal,since=excluded.since`, ref.M, ref.Term, manager.M, manager.Term, time.Now().UnixMilli()); err != nil {
			return err
		}
		mark = &hub.Managed{By: &manager}
	} else {
		if _, err := r.Store.DB.ExecContext(ctx, "DELETE FROM managed_agents WHERE machine=? AND terminal=?", ref.M, ref.Term); err != nil {
			return err
		}
	}
	k := key(ref.M, ref.Term)
	delete(r.absent, k)
	if a, ok := r.agents[k]; ok {
		a.Managed = mark
		r.agents[k] = a
		r.publish(Delta{Upsert: []hub.Agent{a}})
	}
	return nil
}

// CleanupManaged measures continuous absence only after an up machine's snapshot.
// A disconnect resets pending clocks. A manager already away remains away
// until seen again on an up, ready machine.
func (r *Registry) CleanupManaged(ctx context.Context, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows, err := r.Store.DB.QueryContext(ctx, "SELECT machine,terminal,by_machine,by_terminal FROM managed_agents WHERE by_machine IS NOT NULL")
	if err != nil {
		return err
	}
	type link struct{ worker, manager hub.AgentRef }
	var links []link
	for rows.Next() {
		var pair link
		if err = rows.Scan(&pair.worker.M, &pair.worker.Term, &pair.manager.M, &pair.manager.Term); err != nil {
			rows.Close()
			return err
		}
		links = append(links, pair)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	absent := make(map[string]time.Time)
	managerAbsent := make(map[string]managerAbsence)
	absentForMinute := func(ref hub.AgentRef) bool {
		k := key(ref.M, ref.Term)
		if _, present := r.agents[k]; present || !r.ready[ref.M] || r.machines[ref.M].State != "up" {
			return false
		}
		since, ok := r.absent[k]
		if !ok {
			since = now
		}
		absent[k] = since
		return now.Sub(since) >= time.Minute
	}
	managerAway := func(ref hub.AgentRef) bool {
		k := key(ref.M, ref.Term)
		absence := r.managerAbsent[k]
		if r.ready[ref.M] && r.machines[ref.M].State == "up" {
			if _, present := r.agents[k]; present {
				return false
			}
			if absence.since.IsZero() {
				absence.since = now
			}
			absence.away = absence.away || now.Sub(absence.since) >= time.Minute
		}
		if !absence.since.IsZero() {
			managerAbsent[k] = absence
		}
		return absence.away
	}
	var changed []hub.Agent
	for _, pair := range links {
		if absentForMinute(pair.worker) {
			if _, err = r.Store.DB.ExecContext(ctx, "DELETE FROM managed_agents WHERE machine=? AND terminal=?", pair.worker.M, pair.worker.Term); err != nil {
				return err
			}
			continue
		}
		away := managerAway(pair.manager)
		k := key(pair.worker.M, pair.worker.Term)
		if a, ok := r.agents[k]; ok && a.Managed != nil && a.Managed.Away != away {
			a.Managed = &hub.Managed{By: a.Managed.By, Away: away}
			changed = append(changed, a)
		}
	}
	r.absent, r.managerAbsent = absent, managerAbsent
	for _, a := range changed {
		r.agents[key(a.M, a.Term)] = a
	}
	if len(changed) != 0 {
		r.publish(Delta{Upsert: changed})
	}
	return nil
}

func (r *Registry) SetChat(m, t string, view hub.ChatView, unread int, question *hub.ChatQuestion, firstLine string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := key(m, t)
	a, ok := r.agents[k]
	if !ok || a.Stale || !r.ready[m] {
		return
	}
	if a.Chat != nil && *a.Chat == view && a.UnreadChat == unread &&
		equalChatQuestion(a.ChatQuestion, question) && a.ChatLine == firstLine {
		return
	}
	a.Chat, a.UnreadChat, a.ChatQuestion, a.ChatLine = &view, unread, question, firstLine
	r.agents[k] = a
	r.emitAgent(a, true)
}

func equalChatQuestion(a, b *hub.ChatQuestion) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func chatLine(a hub.Agent) hub.Agent {
	if a.UnreadChat != 0 {
		a.Line2, _ = json.Marshal(map[string]string{"src": "chat", "text": a.ChatLine})
	}
	return a
}
