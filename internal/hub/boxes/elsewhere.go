package boxes

// Another program in the session of a running host agent, such as claude
// --resume in a terminal. The two don't hear each other, and a Resume later goes
// on from only one. So the agent gets no message meanwhile, nor afterwards while
// one would cut off what was said there. If the agent went on by itself, that is
// cut off already: it's saved, for the user to see (unheard.go). The hub ends
// neither of them (docs/decisions.md). Boxes aren't looked at: no terminal of the
// user's is in one.

import (
	"context"
	"log"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	rows "github.com/afq984/noclip/internal/transcript/claude"
)

const (
	// lookEvery is how often the live loop looks, beside its look before each
	// message. An idle loop passes once a second.
	lookEvery = 900 * time.Millisecond
	// lookAfter is how long the end of a session's file is looked at after another
	// program went, or after the hub came, which may have missed one. And how long
	// what was known holds while it can't be read again.
	lookAfter = 10 * time.Second
)

// others is what a live loop knows of other programs in its agents' sessions.
type others struct {
	looked, unread time.Time // unread is since when the registry can't be
	logged         map[string]bool

	mu   sync.Mutex // the loop alone writes the rest, and takes it only for that
	home string
	of   map[string]elsewhere // by run
}

type elsewhere struct {
	session string            // the agent's, which all of this is about
	now     *hub.BoxElsewhere // "open" or "written", as the app is told
	// closed is that of the agent's input. A message to it is refused, not held.
	closed bool
	came   int64        // while open, when its program started or came to the session
	path   string       // the session's file, once there is one
	shown  int64        // its size when the page was last told to read it
	sides  claude.Sides // what was said in it, and which of that the agent knows
	size   int64        // of the file, when that was read
	until  time.Time    // read it until then
	lost   time.Time    // since when it can't be read
}

// holds says whether the agent gets no message now.
func (e elsewhere) holds() bool { return e.now != nil && !e.closed }

// lookElsewhere looks once for all agents, and tells what changed. What can't be
// read changes nothing: it must not hold messages back for ever.
func (x *liveLoop) lookElsewhere(ctx context.Context, all []*liveAgent) {
	o := &x.others
	first := o.looked.IsZero()
	o.looked = time.Now()
	since := o.looked.UnixMilli()
	if first {
		since = 0 // what is there already came at a time nobody knows
	}
	// A new run counts before it's ready: the pass that finds it so writes to it.
	// One that is being stopped counts to its end: no later run looks at its time.
	all = slices.DeleteFunc(slices.Clone(all), func(a *liveAgent) bool { return a.startup == "failed" || a.harness != "claude" })
	if x.local.id != launch.HostID || len(all) == 0 {
		o.know(nil)
		return
	}
	if o.home == "" {
		b, err := records{x.local.db}.load(ctx, x.local.id)
		if err != nil {
			return // the next look tries again
		}
		o.mu.Lock()
		o.home, o.logged = b.Home, make(map[string]bool)
		o.mu.Unlock()
	}
	holders, bad, ok := o.read()
	if !ok {
		return
	}
	for _, why := range bad {
		o.log("an entry of Claude Code's live sessions can't be judged: " + why)
	}
	said, err := readSaid(ctx, x.local.db, x.local.id)
	if err != nil {
		o.log("what was said elsewhere can't be read from the records: " + err.Error())
		return
	}
	of := make(map[string]elsewhere)
	for _, a := range all {
		was, known := o.of[a.Run]
		is := was
		if known && was.session != a.session { // it went on in another one
			is = elsewhere{}
		}
		is.closed = a.input != "open"
		saved := said[a.Agent]
		if is.session == "" {
			is.session = a.session
			is.size, is.until = -1, o.looked.Add(lookAfter)
			if is.sides.From = -1; saved.app() != nil {
				is.sides.From = saved.first
			}
		}
		before := is.now
		is.look(o, a.session, holders, bad, saved.app() != nil, since)
		news := is.judge(a, &saved, before, since)
		if news {
			if err := saveSaid(ctx, x.local.db, x.local.id, a.Agent, saved); err != nil {
				o.log("what was said elsewhere can't be saved: " + err.Error())
			}
		}
		// No frame tells of what another program files, nor of its last rows.
		if was.now != nil || is.now != nil {
			if size, ok := is.file(o, a.session); ok && size != is.shown {
				is.shown = size
				x.m.convs.filed(a.AgentRun)
			}
		}
		of[a.Run] = is
		same := known && reflect.DeepEqual(was.now, is.now)
		if tell := x.m.agents.Elsewhere; tell != nil && !same {
			tell(a.AgentRun, is.now)
		}
		if tell := x.m.agents.Changed; tell != nil && (news || !same && (known || is.now != nil)) {
			tell(a.AgentRun)
		}
	}
	o.know(of)
}

func (o *others) know(of map[string]elsewhere) {
	o.mu.Lock()
	o.of = of
	o.mu.Unlock()
}

// read gives the registry. It isn't ok while what was known is still to hold.
func (o *others) read() (holders []claude.Holder, bad map[int]string, ok bool) {
	holders, bad, err := claude.Holders(o.home)
	if err == nil {
		o.unread = time.Time{}
		return holders, bad, true
	}
	o.log("Claude Code's live sessions can't be read: " + err.Error())
	return nil, nil, o.over(&o.unread)
}

// over says whether what began to fail at since, or does now, has failed for lookAfter.
func (o *others) over(since *time.Time) bool {
	if since.IsZero() {
		*since = o.looked
	}
	return o.looked.Sub(*since) >= lookAfter
}

// share says whether another program has a run's session as a message to it is about
// to be written. That may have waited long for another write since the loop's look.
func (o *others) share(run, session string) bool {
	o.mu.Lock()
	home, e := o.home, o.of[run]
	o.mu.Unlock()
	if e.holds() || e.closed || home == "" { // or it's a box
		return e.holds()
	}
	all, _, err := claude.Holders(home)
	_, rest := claude.Others(all, session)
	return err == nil && len(rest) > 0
}

// log says each thing once in an opening.
func (o *others) log(what string) {
	if !o.logged[what] {
		o.logged[what] = true
		log.Printf("box %s: %s", launch.HostID, what)
	}
}

// look finds which program has the session now, and reads what was added to its
// file. saved says that the records have words the agent may yet get to know, and
// since is the time of a change.
func (e *elsewhere) look(o *others, session string, holders []claude.Holder, bad map[int]string, saved bool, since int64) {
	own, rest := claude.Others(holders, session)
	if own.PID != 0 && own.Entrypoint != claude.Terminal {
		e.sides.Own = own
	}
	open := e.now != nil && e.now.State == "open"
	// An entry that is being written, this one or the agent's own, ends nothing.
	still := open && (bad[e.now.PID] != "" || slices.ContainsFunc(holders, func(h claude.Holder) bool { return h.PID == e.now.PID && h.Session == session }))
	switch {
	case still:
	case len(rest) > 0:
		h := rest[max(0, slices.IndexFunc(rest, func(h claude.Holder) bool { return h.Entrypoint == claude.Terminal }))]
		e.now = &hub.BoxElsewhere{State: "open", Terminal: h.Entrypoint == claude.Terminal, Since: since, PID: h.PID}
		e.came = h.Started
		if since > 0 { // it may have opened another session first
			e.came = max(e.came, since-2*lookEvery.Milliseconds())
		}
	case open:
		e.now = nil
	}
	written := e.now != nil && e.now.State == "written"
	if still || len(rest) > 0 {
		e.until = o.looked.Add(lookAfter)
	} else if !written && !saved && o.looked.After(e.until) {
		return // no other program can have written
	}
	size, ok := e.file(o, session)
	if ok && size == e.size {
		e.lost = time.Time{}
		return
	}
	if e.sides.Own.PID == 0 {
		return // without the agent's own entry nobody can tell
	}
	if err := e.sides.Read(e.path); err != nil {
		if ok {
			o.log("a session's file can't be read: " + err.Error())
		}
		if written && o.over(&e.lost) { // or messages would wait for good
			e.sides, e.size = claude.Sides{Own: e.sides.Own, From: e.sides.From}, -1
		}
		return
	}
	e.size, e.lost = size, time.Time{}
}

// judge tells by what was said whether the agent may get messages. Words that go
// on from its own last ones a Resume takes in, so it gets none until then. Without
// the others it went on already, or does when its turn ends. Those go to saved,
// and judge says whether that changed.
func (e *elsewhere) judge(a *liveAgent, saved *saidRow, was *hub.BoxElsewhere, since int64) (changed bool) {
	open := e.now != nil && e.now.State == "open"
	cut := a.turn || e.sides.Wrote > e.came // while it's open, whether what is said won't reach the agent
	var next string                         // the program whose words a Resume takes in
	var apart []claude.Said
	for _, w := range e.sides.Unknown() {
		switch {
		case saved.dismissed && w.Off <= saved.last:
		case saved.app() != nil && saved.first <= w.Off && w.Off <= saved.last:
			apart = append(apart, w)
		case w.At < e.sides.Own.Started: // the run before saw to it, or the user gave it up themselves
		case a.turn || w.Apart:
			apart = append(apart, w)
			cut = cut || w.At >= e.came
		default:
			next = w.By
		}
	}
	if n := len(apart); n > 0 {
		gone := !open && was != nil && was.State == "open"
		if last := apart[n-1]; last.ID != saved.said || gone {
			if was != nil && was.State == "written" {
				since = was.Since
			}
			*saved = saidRow{session: a.session, own: e.sides.Own.Entrypoint, said: last.ID, first: apart[0].Off, last: last.Off,
				terminal: last.By == claude.Terminal, since: since}
			changed = true
		}
	} else if saved.app() != nil && e.sides.Knows(saved.said) {
		*saved, changed = saidRow{}, true
	}
	switch {
	case open && cut != e.now.Both:
		now := *e.now // the app's list has the old one
		now.Both, e.now = cut, &now
	case open:
	case next == "":
		e.now = nil
	case e.now == nil:
		e.now = &hub.BoxElsewhere{State: "written", Terminal: next == claude.Terminal, Since: since}
	}
	return changed
}

// file finds the session's file, and says how big it is. There is none before the
// first message.
func (e *elsewhere) file(o *others, session string) (size int64, ok bool) {
	return sizeOf(rows.Find, o.home, session, &e.path)
}

// sizeOf is how big a session's file in the user's home is. path keeps where find found it.
func sizeOf(find func(home, session string) (string, error), home, session string, path *string) (size int64, ok bool) {
	if *path == "" {
		*path, _ = find(home, session)
	}
	file, err := os.Stat(*path)
	if err != nil {
		*path = "" // it may be elsewhere now
		return 0, false
	}
	return file.Size(), true
}
