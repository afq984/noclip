package boxes

// Another program in the session of a running host agent, such as claude
// --resume in a terminal. The two don't hear each other, and Claude Code later
// goes on from what was written last. So the agent gets no message meanwhile, nor
// afterwards while one would cut off what was said there. The hub ends neither
// of them (docs/decisions.md). Boxes aren't looked at: no terminal of the user's
// is in one.

import (
	"context"
	"log"
	"os"
	"reflect"
	"slices"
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
	// program went, or after the hub came, which may have missed one.
	lookAfter = 10 * time.Second
)

// others is what a live loop knows of other programs in its agents' sessions.
type others struct {
	looked time.Time
	home   string
	of     map[string]elsewhere // by run
	logged map[string]bool
}

type elsewhere struct {
	now   *hub.BoxElsewhere // as the app is told
	own   claude.Holder     // the agent's own process, once its entry was read
	path  string            // the session's file, once there is one
	shown int64             // its size when the page was last told to read it
	size  int64             // of the file, when its last words were looked at
	until time.Time         // look at them until then
}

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
	all = slices.DeleteFunc(slices.Clone(all), func(a *liveAgent) bool { return a.startup != "ready" || a.input != "open" })
	if x.local.id != launch.HostID || len(all) == 0 {
		o.of = nil
		return
	}
	if o.home == "" {
		b, err := records{x.local.db}.load(ctx, x.local.id)
		if err != nil {
			return // the next look tries again
		}
		o.home, o.logged = b.Home, make(map[string]bool)
	}
	holders, bad, err := claude.Holders(o.home)
	if err != nil {
		o.log("Claude Code's live sessions can't be read: " + err.Error())
		return
	}
	for _, why := range bad {
		o.log("an entry of Claude Code's live sessions can't be judged: " + why)
	}
	of := make(map[string]elsewhere)
	for _, a := range all {
		was, known := o.of[a.Run]
		is := was
		if !known {
			is.size, is.until = -1, o.looked.Add(lookAfter)
		}
		is.look(o, a.session, holders, bad, since)
		// No frame tells of what another program files, nor of its last rows.
		if was.now != nil || is.now != nil {
			if size, ok := is.file(o, a.session); ok && size != is.shown {
				is.shown = size
				x.m.convs.filed(a.AgentRun)
			}
		}
		of[a.Run] = is
		if known && reflect.DeepEqual(was.now, is.now) {
			continue
		}
		if tell := x.m.agents.Elsewhere; tell != nil {
			tell(a.AgentRun, is.now)
		}
		if tell := x.m.agents.Changed; tell != nil && (known || is.now != nil) {
			tell(a.AgentRun)
		}
	}
	o.of = of
}

// log says each thing once in an opening.
func (o *others) log(what string) {
	if !o.logged[what] {
		o.logged[what] = true
		log.Printf("box %s: %s", launch.HostID, what)
	}
}

// look finds what is so now. since is the time of a change it finds.
func (e *elsewhere) look(o *others, session string, holders []claude.Holder, bad map[int]string, since int64) {
	own, rest := claude.Others(holders, session)
	if own.PID != 0 && own.Entrypoint != claude.Terminal {
		e.own = own
	}
	if e.now != nil && e.now.State == "open" {
		// An entry that is being written, this one or the agent's own, ends nothing.
		pid := e.now.PID
		if bad[pid] != "" || slices.ContainsFunc(holders, func(h claude.Holder) bool { return h.PID == pid && h.Session == session }) {
			e.until = o.looked.Add(lookAfter)
			return
		}
	}
	if len(rest) > 0 {
		h := rest[max(0, slices.IndexFunc(rest, func(h claude.Holder) bool { return h.Entrypoint == claude.Terminal }))]
		e.now = &hub.BoxElsewhere{State: "open", Terminal: h.Entrypoint == claude.Terminal, Since: since, PID: h.PID}
		e.until = o.looked.Add(lookAfter)
		return
	}
	if e.now == nil && o.looked.After(e.until) {
		return
	}
	written := e.now != nil && e.now.State == "written"
	if !written {
		e.now = nil
	}
	size, ok := e.file(o, session)
	if !ok || size == e.size {
		return
	}
	by, err := claude.SaidElsewhere(e.path, e.own)
	if err != nil {
		o.log("the end of a session's file can't be read: " + err.Error())
		return
	}
	e.size = size
	if by == "" {
		e.now = nil
	} else if !written {
		e.now = &hub.BoxElsewhere{State: "written", Terminal: by == claude.Terminal, Since: since}
	}
}

// file finds the session's file, and says how big it is. There is none before the
// first message.
func (e *elsewhere) file(o *others, session string) (size int64, ok bool) {
	if e.path == "" {
		e.path, _ = rows.Find(o.home, session)
	}
	file, err := os.Stat(e.path)
	if err != nil {
		return 0, false
	}
	return file.Size(), true
}
