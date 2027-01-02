package boxes

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// ask is a line of a script: the CLI's request to use a tool, with the fields
// that say what kind it is.
func ask(id, tool, more string) string {
	return fmt.Sprintf(`printf '%%s\n' '{"type":"control_request","request_id":"%s","request":{"subtype":"can_use_tool",`+
		`"tool_name":"%s","tool_use_id":"use-%s","input":{}%s}}' | tee -a "$dir/out"; `, id, tool, id, more)
}

// hears keeps the next line the agent is sent.
const hears = `read -r line || exit 7; printf '%s\n' "$line" >>"$dir/in"; `

func requestID(n int) string { return adapter.LineID("test", "request", fmt.Sprint(n)) }

// sent is what an agent was sent after its Initialize, one answer to a line.
func sent(t *testing.T, dir string) []string {
	t.Helper()
	data, err := os.ReadFile(dir + "/in")
	check(t, err)
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")[1:]
}

// refuses reports whether a line is the refusal of the request.
func refuses(line string, n int, why string) bool {
	return strings.Contains(line, `"request_id":"`+requestID(n)+`"`) && strings.Contains(line, `"behavior":"deny"`) &&
		strings.Contains(line, "noclip refused this") && strings.Contains(line, why)
}

// A request for permission is refused once, in a turn and between turns, also
// with a damaged mark, and is never an open question. The agent's own questions
// and what isn't recognised get nothing.
func TestRefusePermission(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	const own = `,"requires_user_interaction":true`
	dir := f.agent(t, id, "a", "wait go; "+
		ask(requestID(1), "Bash", `,"decision_reason":"Dangerous."`)+hears+
		ask(requestID(1), "Bash", "")+ // said again
		ask(requestID(2), "AskUserQuestion", own)+
		ask(requestID(3), "ExitPlanMode", "")+
		ask(requestID(4), "mcp__server__tool", own)+
		ask(requestID(5), "Bash", `,"requires_user_interaction":null`)+hears+
		strings.Replace(ask(requestID(6), "Bash", ""), "can_use_tool", "elicitation", 1)+
		// The last one is asked in a turn.
		`printf '{"type":"command_lifecycle","command_uuid":"`+requestID(8)+`","state":"started"}\n' | tee -a "$dir/out"; `+
		ask(requestID(7), "Write", `,"requires_user_interaction":false`)+hears+
		`touch "$dir/done"; wait quit`)
	until(t, "ready", func() bool { return strings.HasPrefix(f.run(t, id, "a"), "ready") })
	check(t, os.WriteFile(dir+"/go", nil, 0600))
	until(t, "both refusals", func() bool { _, err := os.Stat(dir + "/done"); return err == nil })
	f.quiet(id, "a")
	got := sent(t, dir)
	if len(got) != 3 || !refuses(got[0], 1, "Its reason: Dangerous. Don't") || !refuses(got[1], 5, "A rule in the settings asks.") ||
		!refuses(got[2], 7, "A rule in the settings asks.") {
		t.Fatal("was sent", got)
	}
	var questions, saved int
	check(t, f.db.DB.QueryRow(`SELECT (SELECT count(*) FROM box_events WHERE kind='question' AND question IN (?,?,?)),
		(SELECT count(*) FROM box_requests WHERE kind='refuse')`, requestID(1), requestID(5), requestID(7)).Scan(&questions, &saved))
	var turns string
	check(t, f.db.DB.QueryRow(`SELECT group_concat(coalesce(turn,'')<>'' ORDER BY end_offset) FROM box_events WHERE kind='permission'`).Scan(&turns))
	if turns != "0,0,0,1" {
		t.Error("asked in turns", turns)
	}
	if questions != 0 || saved != 3 {
		t.Error(questions, "questions,", saved, "refusals saved")
	}
}

// An agent that ends before its request is refused is owed nothing any more, and the log
// says nothing of it.
func TestRefuseTooLate(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	f.agent(t, id, "a", ask(requestID(1), "Bash", "")+"exit 0")
	f.ended(t, id, "a")
	var said logged
	log.SetOutput(&said)
	defer log.SetOutput(os.Stderr)
	a := &liveAgent{child: f.childOf(t, id, "a"), AgentRun: AgentRun{Agent: "a"}}
	x := &liveLoop{router: f.opened(t, id), m: f.m}
	f.exec(t, "DELETE FROM box_requests WHERE kind='refuse'") // if it was in time
	p, owed, err := (records{f.db}).owedRefusal(t.Context(), a.child)
	check(t, err)
	if err := x.refusePermission(t.Context(), a.child, p); !owed || !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(owed, err)
	}
	check(t, x.refuseOwed(t.Context(), a))
	x.beside.Wait()
	if got := said.String(); strings.Contains(got, "not refused") {
		t.Errorf("the log says %q", got)
	}
}

// The hub ends between seeing a request and saving its refusal, or between
// saving and writing it. The next one refuses it, once.
func TestRefuseAfterRestart(t *testing.T) {
	for _, saved := range []bool{false, true} {
		t.Run(fmt.Sprint("saved ", saved), func(t *testing.T) {
			f := liveFleet(t, 1)
			id := f.ids[0]
			// A temporary trigger goes with the hub, which reopens the store.
			f.exec(t, "CREATE TEMP TRIGGER cut BEFORE INSERT ON box_requests WHEN new.kind='refuse' BEGIN SELECT RAISE(ABORT,'cut'); END")
			dir := f.agent(t, id, "a", ask(requestID(1), "Bash", "")+hears+`touch "$dir/done"; wait quit`)
			until(t, "the request", func() (seen bool) {
				check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_events WHERE kind='permission'").Scan(&seen))
				return seen
			})
			f.hub(t)
			if saved {
				var k child
				check(t, f.db.DB.QueryRow("SELECT box,job,instance,start_id,process FROM box_starts").Scan(&k.Box, &k.Job, &k.Instance, &k.ID, &k.Process))
				w, err := refusal(k, permission{harness: "claude", request: requestID(1)})
				check(t, err)
				_, send, err := (records{f.db}).recordInput(t.Context(), w, false)
				check(t, err)
				if !send {
					t.Fatal("not saved")
				}
			}
			check(t, f.m.SetRunning(t.Context(), id, f.s, true))
			until(t, "the refusal", func() bool { _, err := os.Stat(dir + "/done"); return err == nil })
			f.quiet(id, "a")
			if got := sent(t, dir); len(got) != 1 || !refuses(got[0], 1, "") {
				t.Fatal("was sent", got)
			}
			var outcomes string
			check(t, f.db.DB.QueryRow(`SELECT group_concat(i.outcome) FROM box_requests r JOIN box_inputs i USING(box,source,request_key)
				WHERE r.kind='refuse'`).Scan(&outcomes))
			want := "written"
			if saved {
				want = "notWritten,written"
			}
			if outcomes != want {
				t.Error("outcomes", outcomes)
			}
		})
	}
}

// An agent whose output is faulted takes no input, so nothing is owed to it, or
// the loop would try, and log, for as long as it runs.
func TestRefuseFaulted(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	f.exec(t, "CREATE TEMP TRIGGER cut BEFORE INSERT ON box_requests WHEN new.kind='refuse' BEGIN SELECT RAISE(ABORT,'cut'); END")
	f.agent(t, id, "a", ask(requestID(1), "Bash", "")+"wait quit")
	until(t, "the request", func() (seen bool) {
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_events WHERE kind='permission'").Scan(&seen))
		return seen
	})
	var k child
	check(t, f.db.DB.QueryRow("SELECT box,job,instance,start_id,process FROM box_starts").Scan(&k.Box, &k.Job, &k.Instance, &k.ID, &k.Process))
	owed := func() bool {
		_, ok, err := records{f.db}.owedRefusal(t.Context(), k)
		check(t, err)
		return ok
	}
	if !owed() {
		t.Fatal("nothing is owed")
	}
	f.exec(t, fmt.Sprintf(`INSERT INTO box_stream_ranges(box,instance,process,stream,kind,start_offset,code,reason)
		VALUES('%s','%s',%d,'stdout','fault',0,'test','')`, k.Box, k.Instance, k.Process))
	if owed() {
		t.Error("a faulted agent is owed a refusal")
	}
}

// Kill the hub at random moments while agents ask. Each request is refused
// exactly once.
func TestRefuseKilledHub(t *testing.T) {
	const requests = 4
	script := ""
	for n := range requests {
		script += ask(requestID(n), "Bash", "") + hears + "sleep .05; "
	}
	if os.Getenv(superviseCut) != "" {
		superviseWorker(t, func(m *Manager, id string, s Setup) {
			m.mu.Lock()
			r := m.routers[id]
			m.mu.Unlock()
			if r == nil || !m.open(id) {
				return
			}
			dir, err := os.MkdirTemp(os.Getenv(liveCut), "")
			check(t, err)
			startAgent(t.Context(), r, rand.Text(), script, dir)
		})
		return
	}
	dirs := t.TempDir()
	t.Setenv(liveCut, dirs)
	f := newFleet(t, 4)
	for _, id := range f.ids {
		check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	}
	life := 200 * time.Millisecond
	f.killed(t, func(hubs int) time.Duration {
		var all int
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_processes").Scan(&all))
		if all >= 30 && hubs >= 30 || hubs == 200 {
			return 0
		} else if all < hubs {
			life += 100 * time.Millisecond
		}
		return life
	})
	f.hub(t)
	// How long all of them take depends on the machine's load, so it waits as long
	// as one after the other is released.
	left := func() (n int) {
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_processes WHERE forget_state<>'forgotten'").Scan(&n))
		return n
	}
	for n := left(); n > 0; {
		until(t, fmt.Sprintf("the next of %d agents to be released", n), func() bool { return left() < n })
		n = left()
	}
	files, err := filepath.Glob(filepath.Join(dirs, "*", "in"))
	check(t, err)
	for _, name := range files {
		got := sent(t, filepath.Dir(name))
		if len(got) != requests {
			t.Errorf("%s: sent %d refusals", name, len(got))
			continue
		}
		for n, line := range got {
			if !refuses(line, n, "") {
				t.Errorf("%s: answer %d is %s", name, n, line)
			}
		}
	}
	var again, unwritten int
	check(t, f.db.DB.QueryRow(`SELECT count(*) FILTER (WHERE i.outcome='notWritten'),count(*) FILTER (WHERE i.outcome<>'written')
		FROM box_requests r JOIN box_inputs i USING(box,source,request_key) WHERE r.kind='refuse'`).Scan(&again, &unwritten))
	t.Logf("%d agents, %d refusals cut off before their write", len(files), again)
	// The hub may die between saving an agent and starting it.
	if len(files) < 20 || unwritten != again {
		t.Errorf("%d agents, %d refusals unsettled", len(files), unwritten-again)
	}
}

// Where a tap cuts the hub off, at one request.
const (
	passes  = iota
	unsent  // the box never gets it
	waiting // the box gets it, and the hub hears nothing while it's under way
	unheard // the box answers it, and the hub doesn't hear
	stuck   // the box never gets it, and the hub waits until it goes away
	doubted // the box can't say what became of it
)

// tap stands between the hub and a box, at the box's socket.
type tap struct {
	mu    sync.Mutex
	at    func(wire.Request) int // under mu; nil passes all
	hubs  []net.Conn
	asked []string
}

func tapBox(t *testing.T, root, id string) *tap {
	t.Helper()
	path := launch.SocketPath(root, id)
	check(t, os.Rename(path, path+".box"))
	l, p := listen(t, root, id), &tap{}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			p.hubs = append(p.hubs, c)
			p.mu.Unlock()
			go p.serve(c, path+".box")
		}
	}()
	return p
}

func (p *tap) serve(hub net.Conn, path string) {
	defer hub.Close()
	box, err := net.Dial("unix", path)
	if err != nil {
		return
	}
	defer box.Close()
	var theirs, ours wire.Hello
	if wire.Read(box, &theirs) != nil || wire.Write(hub, theirs) != nil ||
		wire.Read(hub, &ours) != nil || wire.Write(box, ours) != nil {
		return
	}
	for {
		var q wire.Request
		var a wire.Reply
		if wire.Read(hub, &q) != nil {
			return
		}
		p.mu.Lock()
		p.asked = append(p.asked, q.Op)
		at := passes
		if p.at != nil {
			at = p.at(q)
		}
		p.mu.Unlock()
		switch at {
		case unsent:
			p.cut()
			return
		case stuck:
			hub.Read(make([]byte, 1))
			return
		}
		if wire.Write(box, q) != nil {
			return
		}
		if at == waiting {
			p.cut()
		}
		if wire.Read(box, &a) != nil {
			return
		}
		if at == doubted {
			a, at = wire.Reply{Outcome: "unknown"}, passes
		}
		if at == unheard {
			p.cut()
		}
		if at != passes || wire.Write(hub, a) != nil {
			return
		}
	}
}

// cut drops every connection the hub has to the box.
func (p *tap) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.hubs {
		c.Close()
	}
	p.hubs = nil
}

// once cuts at the first request that is the one meant, and counts that in n.
func once(at int, is func(wire.Request) bool, n *atomic.Int32) func(wire.Request) int {
	return func(q wire.Request) int {
		if n.Load() == 0 && is(q) {
			n.Add(1)
			return at
		}
		return passes
	}
}

// An agent that isn't reading is owed a refusal while an earlier hub's write of
// a message to it is still open. The next hub finds both at once. The message
// goes first, and both arrive once, wherever the hub is cut off on the way.
func TestRefuseBehindOldWrite(t *testing.T) {
	asks := func(q wire.Request) bool { return q.Op == "query" }
	refuse := func(q wire.Request) bool {
		return q.Op == "write" && bytes.Contains(q.Data, []byte(requestID(1)))
	}
	long := strings.Repeat("x", 100<<10) // more than a pipe holds
	for _, c := range []struct {
		name, refusals string
		at             int
		is             func(wire.Request) bool
	}{
		{"not cut", "written", passes, nil},
		{"asking about the write", "written", waiting, asks},
		{"refusal never sent", "notWritten,written", unsent, refuse},
		{"refusal's answer lost", "written", unheard, refuse},
		// The box never got the message, so it's held again and the two may pass each other.
		{"message never sent", "written", stuck, func(q wire.Request) bool { return q.Op == "write" && len(q.Data) > len(long) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := liveFleet(t, 1)
			f.paired(t, "device")
			id := f.ids[0]
			p := tapBox(t, f.s.RuntimeDir, id)
			f.hub(t) // through the tap
			f.opened(t, id)
			dir := f.agent(t, id, "a", `wait ask; `+ask(requestID(1), "Bash", "")+
				`wait go; while read -r line; do printf '%s\n' "$line" >>"$dir/in"; done`)
			until(t, "the agent", func() bool { return f.run(t, id, "a") == "ready open - kept live" })
			var cuts atomic.Int32
			arm := func() {
				p.mu.Lock()
				defer p.mu.Unlock()
				p.asked = nil
				if c.is != nil {
					p.at = once(c.at, c.is, &cuts)
				}
			}
			if c.at == stuck {
				arm()
			}
			message := f.message(t, "device", id, "a", long)
			until(t, "the write", func() bool { return f.says(t, id, message) == "dispatched pending -" })
			check(t, os.WriteFile(dir+"/ask", nil, 0600))
			count := func(query string) (n int) {
				check(t, f.db.DB.QueryRow(query).Scan(&n))
				return n
			}
			until(t, "the request", func() bool { return count("SELECT count(*) FROM box_events WHERE kind='permission'") == 1 })
			f.m.Bar()
			if !f.m.Close() {
				t.Fatal("shutdown left a box call behind")
			}
			f.m = nil
			if c.at != stuck {
				arm()
			}
			if n := count("SELECT count(*) FROM box_requests WHERE kind='refuse'"); n != 0 {
				t.Fatal(n, "refusals saved behind an open write")
			}
			f.hub(t)
			if c.at != stuck {
				until(t, "the question about the write", func() bool {
					p.mu.Lock()
					defer p.mu.Unlock()
					return slices.Contains(p.asked, "query")
				})
				if n := count("SELECT count(*) FROM box_requests WHERE kind='refuse'"); n != 0 {
					t.Fatal(n, "refusals saved behind an open write")
				}
			}
			check(t, os.WriteFile(dir+"/go", nil, 0600))
			until(t, "both", func() bool {
				return f.says(t, id, message) == "dispatched written -" &&
					count("SELECT count(*) FROM box_requests JOIN box_inputs USING(box,source,request_key) WHERE kind='refuse' AND outcome='written'") == 1 &&
					len(sent(t, dir)) >= 2
			})
			time.Sleep(time.Second) // for anything sent twice
			got := sent(t, dir)
			if c.at == stuck && len(got) == 2 && refuses(got[0], 1, "") {
				got[0], got[1] = got[1], got[0]
			}
			if len(got) != 2 || !strings.Contains(got[0], long) || !refuses(got[1], 1, "") {
				for _, line := range got {
					t.Errorf("was sent %d bytes: %.120s", len(line), line)
				}
				t.Fatal("want the message and then the refusal")
			}
			var outcomes string
			check(t, f.db.DB.QueryRow(`SELECT group_concat(outcome ORDER BY input_id) FROM box_requests
				JOIN box_inputs USING(box,source,request_key) WHERE kind='refuse'`).Scan(&outcomes))
			if outcomes != c.refusals || c.is != nil && cuts.Load() != 1 {
				t.Error("refusals", outcomes, "cuts", cuts.Load())
			}
		})
	}
}
