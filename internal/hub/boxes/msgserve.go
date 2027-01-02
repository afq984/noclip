package boxes

// The hub's end of noclip-api: one socket for each open box, in the box's own
// journal folder, and who may ask for what (docs/design/agent-messages.md).

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/msgwire"
	"golang.org/x/sys/unix"
)

// ListenMessages makes a box's message socket in its journal folder under state.
// The box can write there, so what it put in the socket's place is removed, or
// refused if it is a folder, and never followed. The folder's mode is what keeps
// others out: changing the socket's would follow a link put there meanwhile. The
// socket stays when it is closed, as its name may be another thing by then.
func ListenMessages(state, box string) (*net.UnixListener, error) {
	root, err := unix.Open(state, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(root)
	all, err := privateEntry(root, "boxes", privateDir)
	if err != nil {
		return nil, err
	}
	defer unix.Close(all)
	dir, err := privateEntry(all, box, privateDir)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dir)
	name := path.Base(msgwire.BoxSocket)
	if err := unix.Unlinkat(dir, name, 0); err != nil && err != unix.ENOENT {
		return nil, fmt.Errorf("remove the old %s: %w", name, err)
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: fmt.Sprintf("/proc/self/fd/%d/%s", dir, name), Net: "unix"})
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(false)
	return l, nil
}

// A connection has msgLife. The answer goes out by msgAnswer, and what is asked
// goes on without the connection. A box has msgCalls of each at a time.
var msgLife, msgAnswer = 10 * time.Second, 9 * time.Second

const msgCalls = 8

// msgServer answers the agents of one opening of a box.
type msgServer struct {
	m     *Manager
	box   string
	s     Setup
	ctx   context.Context // ends when the box closes
	saves chan struct{}   // one for each request that is being saved

	idleMu sync.Mutex
	idle   map[string]idleResult // last deferred result observed idle, by receiver

	listed sync.Mutex // over the reading that list answers from
	agents []hub.Agent
	read   time.Time // when it was begun; zero: read again
}

// listAge is how old a reading of the box's agents list may answer from. A
// reading takes the lock of the app's own list, so an agent that asks without
// pause would delay what the app shows.
var listAge = time.Second

// shown is the box's agents as the app has them, from a reading not yet listAge old.
func (x *msgServer) shown() []hub.Agent {
	x.listed.Lock()
	defer x.listed.Unlock()
	if now := time.Now(); now.Sub(x.read) >= listAge {
		x.agents, x.read = x.s.Shown(x.box), now
	}
	return slices.Clone(x.agents)
}

// changed has the next list read again, after what an agent did here.
func (x *msgServer) changed() {
	x.listed.Lock()
	defer x.listed.Unlock()
	x.read = time.Time{}
}

// serveMessages answers a box's agents until stop is called. Without the socket
// the box works as ever, but its agents reach nobody until it opens again.
func (m *Manager) serveMessages(box string, s Setup) (stop func()) {
	if len(s.RunKey) == 0 || s.Shown == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(m.ctx)
	var l *net.UnixListener
	r := records{m.store}
	b, err := r.load(ctx, box)
	if err == nil {
		settings, unread := r.settings(ctx, box, b.Launch)
		if err = unread; err == nil {
			l, err = ListenMessages(settings.State, box)
		}
	}
	if err != nil {
		cancel()
		log.Printf("box %s: its agents can't use noclip-api until it opens again: %v", box, err)
		return func() {}
	}
	x := &msgServer{m: m, box: box, s: s, ctx: ctx, saves: make(chan struct{}, msgCalls)}
	var calls sync.WaitGroup
	calls.Go(func() {
		slots := make(chan struct{}, msgCalls)
		for {
			slots <- struct{}{} // others wait in the socket's queue
			c, err := l.Accept()
			for err != nil && ctx.Err() == nil { // as with no descriptor left
				time.Sleep(100 * time.Millisecond)
				c, err = l.Accept()
			}
			if err != nil {
				return
			}
			calls.Go(func() {
				defer func() { <-slots }()
				x.serve(c)
			})
		}
	})
	return func() {
		cancel()
		l.Close()
		calls.Wait()
	}
}

// serve reads one request and writes its answer. A request without its newline
// isn't one: the command says that nothing was saved.
func (x *msgServer) serve(c net.Conn) {
	defer c.Close()
	defer context.AfterFunc(x.ctx, func() { c.Close() })()
	c.SetDeadline(time.Now().Add(msgLife))
	late := time.After(msgAnswer)
	line, err := bufio.NewReader(io.LimitReader(c, msgwire.MaxRequest)).ReadBytes('\n')
	if err != nil && len(line) < msgwire.MaxRequest {
		return
	}
	var q msgwire.Request
	a := sayNo("bad_request", unreadable)
	if err == nil && json.Unmarshal(line, &q) == nil && validVersion(q) {
		a = x.answer(q, line, late)
	}
	if out, err := marshalWire(a); err == nil {
		c.Write(out)
	}
}

func validVersion(q msgwire.Request) bool {
	return q.V == msgwire.Version && q.Effort == "" ||
		q.V == msgwire.EffortVersion && q.Op == "start" && q.Effort != "" ||
		q.V == msgwire.ReceiptVersion && (q.Op == "start" || q.Op == "send" && q.Effort == "")
}

func marshalWire(v any) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

const unreadable = "noclip can't read this request. Nothing was sent."

func sayNo(code, message string) msgwire.Answer { return msgwire.Answer{Error: code, Message: message} }

// asker is the agent whose run asks. The one that started it is "owner" for the
// user's, which is no agent's ID.
type asker struct{ agent, run, starter string }

func (x *msgServer) answer(q msgwire.Request, line []byte, late <-chan time.Time) msgwire.Answer {
	// The run has to be the current one of an agent of this socket's box, so
	// neither another box's token nor a replaced run's is any use here.
	me, err := asker{}, sql.ErrNoRows
	if run, ok := TokenRun(x.s.RunKey, q.Token); ok {
		me.run = run
		err = x.m.store.DB.QueryRowContext(x.ctx, `SELECT d.agent,s.starter FROM box_drivers d JOIN `+starts+` s USING(box,job)
			WHERE d.box=? AND d.job=? AND d.disposition<>'ended'`, x.box, run).Scan(&me.agent, &me.starter)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return sayNo(msgwire.BadToken, "noclip doesn't know this run, or it is over. Nothing was sent.")
	} else if err != nil {
		log.Printf("box %s: a request to noclip-api's socket: %v", x.box, err)
		return sayNo(msgwire.Busy, "noclip can't read its records right now")
	}
	switch q.Op {
	case "present":
		return x.present(me, q, line)
	case "wait":
		return x.wait(me, q.Receipts, late)
	case "list":
		return x.list(me)
	case "models":
		return x.models(me)
	case "start", "send":
		return x.ask(me, q, late)
	case "rename":
		return x.rename(me, q)
	}
	return sayNo("bad_request", unreadable)
}

// rename names the asking agent, or one that it started.
func (x *msgServer) rename(me asker, q msgwire.Request) msgwire.Answer {
	agent := cmp.Or(q.To, me.agent)
	if agent != me.agent {
		var starter string
		err := x.m.store.DB.QueryRowContext(x.ctx, `SELECT s.starter FROM box_drivers d JOIN `+starts+` s USING(box,job)
			WHERE d.box=? AND d.agent=?`, x.box, agent).Scan(&starter)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return x.fault(me, err)
		}
		if starter != me.agent {
			return sayNo("not_allowed", "You can rename yourself and agents you started (`noclip-api list` shows them). Nothing was changed.")
		}
	}
	switch err := x.m.Rename(context.WithoutCancel(x.ctx), x.box, agent, q.Name, ByAgent); {
	case errors.Is(err, ErrUsersName):
		return sayNo("not_allowed", "The user chose this agent's name, so it stays. Nothing was changed, and trying again won't change it.")
	case errors.Is(err, ErrBadName):
		return sayNo("bad_request", fmt.Sprintf("A name is one line of at most %d bytes, with something to see in it. Nothing was changed.", msgwire.MaxName))
	case err != nil:
		return x.fault(me, err)
	}
	x.changed()
	return msgwire.Answer{OK: true, Agent: agent, Name: q.Name}
}

// msgListed is how many agents a list has at most, which fit whatever their names are.
const msgListed = 400

// list is the agents that the asking one started, the newest first, as the app
// has them. It drops the oldest rows once msgListed or msgwire.MaxAnswer is reached.
func (x *msgServer) list(me asker) msgwire.Answer {
	a := msgwire.Answer{OK: true, Agents: []msgwire.Agent{}}
	all := x.shown()
	slices.SortFunc(all, func(a, b hub.Agent) int { return strings.Compare(b.Term, a.Term) })
	// Reserve room for the JSON envelope ({"ok":true,"agents":[...],"more":...}\n).
	// marshalWire appends a trailing newline per row, which also accounts for the comma.
	const envelopeBudget = 64
	used := envelopeBudget
	full := false
	for _, g := range all {
		if g.StartedBy != me.agent {
			continue
		}
		if full || len(a.Agents) == msgListed {
			a.More++
			continue
		}
		row := msgwire.Agent{
			Agent: g.Term, Name: g.Name, Harness: g.Kind,
			State: listedState(g), Model: g.Model, Effort: g.Effort, Since: g.Since,
		}
		b, err := marshalWire(row)
		if err != nil || used+len(b) > msgwire.MaxAnswer {
			full = true
			a.More++
			continue
		}
		used += len(b)
		a.Agents = append(a.Agents, row)
	}
	return a
}

// models lists the harnesses the asking agent can start in this box, with each
// harness's saved models, efforts and default effort (the same lists New agent uses).
func (x *msgServer) models(me asker) msgwire.Answer {
	var callerHarness, callerMode string
	err := x.m.store.DB.QueryRowContext(x.ctx, `SELECT harness,mode FROM `+starts+` WHERE box=? AND job=? AND agent=?`,
		x.box, me.run, me.agent).Scan(&callerHarness, &callerMode)
	if errors.Is(err, sql.ErrNoRows) {
		return sayNo(msgwire.BadToken, "noclip doesn't know this run, or it is over. Nothing was sent.")
	} else if err != nil {
		log.Printf("box %s: models request of agent %s: %v", x.box, me.agent, err)
		return sayNo(msgwire.Busy, "noclip can't read its records right now")
	}
	r := records{x.m.store}
	b, err := r.load(x.ctx, x.box)
	if err != nil {
		log.Printf("box %s: models request of agent %s: %v", x.box, me.agent, err)
		return sayNo(msgwire.Busy, "noclip can't read its records right now")
	}
	settings, err := r.settings(x.ctx, b.ID, b.Launch)
	if err != nil {
		log.Printf("box %s: models request of agent %s: %v", x.box, me.agent, err)
		return sayNo(msgwire.Busy, "noclip can't read its records right now")
	}
	canOwn := keepsTo(callerHarness, callerMode)
	canOther := canOwn && codecs[callerHarness].offered && callerMode != "" && callerMode == codecs[callerHarness].noAsk
	harnesses := []msgwire.Harness{}
	for _, h := range Harnesses() {
		if !h.allows(b.ID) || !slices.Contains(settings.Harnesses, h.Kind) {
			continue
		}
		if h.Kind == callerHarness {
			if !canOwn || len(h.Modes) > 0 && !slices.Contains(h.Modes, callerMode) {
				continue
			}
		} else if !canOther {
			continue
		}
		models := []msgwire.Model{}
		if h.Models {
			offers, err := r.offered(x.ctx, h.Kind)
			if err != nil {
				log.Printf("box %s: models request of agent %s: %v", x.box, me.agent, err)
				return sayNo(msgwire.Busy, "noclip can't read its records right now")
			}
			for _, m := range offers {
				models = append(models, msgwire.Model{
					Value: m.Value, Name: m.Name, Description: m.Description,
					Efforts: m.Efforts, DefaultEffort: m.Usual,
				})
			}
		}
		harnesses = append(harnesses, msgwire.Harness{Harness: h.Kind, Name: h.Name, Models: models})
	}
	return msgwire.Answer{OK: true, Harnesses: harnesses}
}

func listedState(g hub.Agent) string {
	switch g.Driver.State {
	case "starting", "initializing":
		return "starting"
	case "live":
		if !g.Stale {
			return g.Status
		}
	case "stopping", "failed":
		return g.Driver.State
	case "stopped":
		return "exited"
	}
	return "unknown"
}
