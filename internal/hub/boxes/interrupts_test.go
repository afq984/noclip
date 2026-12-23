package boxes

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// turnOf is the open turn of a box's agent as the app has it.
func (f *fixture) turnOf(t *testing.T, box, agent string) string {
	t.Helper()
	all, bad, err := Agents(t.Context(), f.db, box, func(string, string) (hub.Agent, bool, bool) { return hub.Agent{}, false, false })
	check(t, errors.Join(bad, err))
	for _, a := range all {
		if a.Term == agent {
			return a.Turn
		}
	}
	t.Fatal("no agent", agent)
	return ""
}

// interruptPeer is a box that says what its agent wrote and the hub hasn't read,
// and hands on each write.
type interruptPeer struct {
	*fixture
	m      *Manager
	b      box
	k      child
	r      *router
	n      int
	unread atomic.Pointer[string]
	reads  atomic.Int32
	onRead atomic.Pointer[func()] // runs before each read
	writes chan wire.Request
	reply  chan string // the outcome of each
}

func newInterruptPeer(t *testing.T) *interruptPeer {
	m, f, b, l, k, r := stopFixture(t)
	f.paired(t, "device")
	p := &interruptPeer{fixture: f, m: m, b: b, k: k, r: r, writes: make(chan wire.Request, 9), reply: make(chan string)}
	p.unread.Store(new(string))
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go p.serve(c)
		}
	}()
	return p
}

func (p *interruptPeer) serve(c net.Conn) {
	defer c.Close()
	if wire.Write(c, wire.Hello{Version: wire.Version, Instance: p.b.Instance}) != nil || wire.Read(c, &wire.Hello{}) != nil {
		return
	}
	for {
		var q wire.Request
		if wire.Read(c, &q) != nil {
			return
		}
		out := wire.Reply{First: q.Consumed}
		if q.Op == "read" {
			p.reads.Add(1)
			if do := p.onRead.Load(); do != nil {
				(*do)()
			}
			unread := *p.unread.Load()
			at := min(int(q.Offset-q.Consumed), len(unread))
			out.Data = []byte(unread[at:min(at+64<<10, len(unread))])
		} else {
			p.writes <- q
			out = wire.Reply{Outcome: <-p.reply}
		}
		if wire.Write(c, out) != nil {
			return
		}
	}
}

type sendAnswer struct {
	SendState
	error
}

// press sends an Interrupt of a turn.
func (p *interruptPeer) press(t *testing.T, turn string) <-chan sendAnswer {
	p.n++
	q := Send{Device: "device", RID: testRID(p.n), Box: p.b.ID, Agent: firstLine, Kind: "interrupt", Run: p.k.Job, Turn: turn}
	got := make(chan sendAnswer, 1)
	go func() {
		s, err := p.m.Send(t.Context(), q, 1<<10, 0)
		got <- sendAnswer{s, err}
	}()
	return got
}

func (p *interruptPeer) want(t *testing.T, got <-chan sendAnswer, want string) {
	t.Helper()
	select {
	case a := <-got:
		check(t, a.error)
		p.state(t, a.SendState, want)
	case <-time.After(5 * time.Second):
		t.Fatal("no answer")
	}
}

func (p *interruptPeer) state(t *testing.T, s SendState, want string) {
	t.Helper()
	got := strings.Join(strings.Fields(strings.Join(append([]string{s.State, s.Outcome, s.Reason}, s.Receipt...), " ")), " ")
	if got != want || s.Kind != "interrupt" || s.PromptUID != "" || s.Version == 0 {
		t.Fatalf("reads %q, want %q: %+v", got, want, s)
	}
}

// later waits until the last Interrupt reads so.
func (p *interruptPeer) later(t *testing.T, want string) {
	t.Helper()
	var s SendState
	until(t, want, func() bool {
		var err error
		s, _, err = ReadSend(t.Context(), p.db, "device", testRID(p.n))
		check(t, err)
		return strings.HasPrefix(want, s.State) && s.Outcome != "" == strings.Contains(want, " ")
	})
	p.state(t, s, want)
}

func (p *interruptPeer) requests(t *testing.T) (n int) {
	t.Helper()
	check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_requests").Scan(&n))
	return n
}

// What the agent wrote and the hub hasn't read may end the turn. Then the hub
// reads it before it judges which turn is open.
func TestInterruptUnread(t *testing.T) {
	const result = `{"subtype":"success","type":"result"}` + "\n"
	for name, unread := range map[string]string{"result": `{"type":"assistant"}` + "\n" + result, "part of a frame": result[:20],
		"cut in two": strings.Repeat("\n", 64<<10-30) + result} {
		t.Run(name, func(t *testing.T) {
			p := newInterruptPeer(t)
			p.event(t, p.k, "turn", "t", "")
			first := p.turnOf(t, p.b.ID, firstLine)
			p.unread.Store(&unread)
			got := p.press(t, first)
			until(t, "a second look", func() bool { return p.reads.Load() > 4 })
			p.event(t, p.k, "result", "t", "")
			p.event(t, p.k, "turn", "u", "")
			p.unread.Store(new(string))
			p.want(t, got, "done refused turn_changed")
			if next := p.turnOf(t, p.b.ID, firstLine); next == first || next == "" || p.requests(t) != 0 {
				t.Fatalf("the next turn is %q, after %q, with %d requests", next, first, p.requests(t))
			}
		})
	}
	// Other output doesn't hold it up, nor for long an agent that never pauses.
	frame := `{"type":"stream_event","text":"\"type\":\"result\""}` + "\n"
	for name, unread := range map[string]string{"at once": strings.Repeat(frame, 5000), "always in a frame": frame + frame[:20]} {
		t.Run(name, func(t *testing.T) {
			p := newInterruptPeer(t)
			p.event(t, p.k, "turn", "t", "")
			p.unread.Store(&unread)
			begun := time.Now()
			p.want(t, p.press(t, p.turnOf(t, p.b.ID, firstLine)), "sending")
			took, wait := time.Since(begun), time.Duration(0)
			if name != "at once" {
				wait = interruptRead
			}
			if took < wait || took > wait+200*time.Millisecond {
				t.Error("went after", took)
			}
			<-p.writes
			p.reply <- "written"
		})
	}
}

// A turn that ends while its Interrupt is saved: nothing is written, whether the
// hub has read the end or not, and the next turn's Interrupt goes.
func TestInterruptLastLook(t *testing.T) {
	for _, read := range []bool{false, true} {
		t.Run(map[bool]string{false: "unread", true: "read"}[read], func(t *testing.T) {
			p := newInterruptPeer(t)
			p.event(t, p.k, "turn", "t", "")
			first, end := p.turnOf(t, p.b.ID, firstLine), `{"subtype":"success","type":"result"}`+"\n"
			looked := make(chan bool)
			saved := func() {
				if p.requests(t) == 1 { // it's saved
					p.onRead.Store(nil)
					if read {
						p.event(t, p.k, "result", "t", "")
						p.event(t, p.k, "turn", "u", "")
					} else {
						p.unread.Store(&end)
					}
					close(looked)
				}
			}
			p.onRead.Store(&saved)
			p.want(t, p.press(t, first), "sending")
			<-looked
			p.later(t, "done refused turn_changed")
			if !read {
				p.event(t, p.k, "result", "t", "")
				p.event(t, p.k, "turn", "u", "")
				p.unread.Store(new(string))
			}
			got := p.press(t, p.turnOf(t, p.b.ID, firstLine))
			if q := <-p.writes; q.ID != 2 {
				t.Errorf("wrote input %d", q.ID)
			}
			p.want(t, got, "sending")
			p.reply <- "written"
		})
	}
}

// An agent that prints thousands of frames a second is interrupted all the same.
// How long that takes is up to the machine, which may be busy.
func TestInterruptPrinting(t *testing.T) {
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	print := `while needed; do i=0; while [ $i -lt 10 ]; do i=$((i+1)); printf '{"type":"assistant","n":"some words of an answer"}\n'; done; sleep .001; done & `
	dir := f.agent(t, id, "a", print+"sid="+claude.LineID(id, "session", "a")+works)
	within(t, time.Minute, "the agent", func() bool { return f.run(t, id, "a") == "ready open - kept live" })
	d, err := f.loadDriver(t.Context(), id, "a")
	check(t, err)
	for range 5 {
		f.message(t, "device", id, "a", "go")
		var turn string
		within(t, time.Minute, "a turn", func() bool { turn = f.turnOf(t, id, "a"); return turn != "" })
		begun := time.Now()
		s, err := f.m.Send(t.Context(), Send{Device: "device", RID: randomRID(), Box: id, Agent: "a", Kind: "interrupt", Run: d.Job, Turn: turn}, 1<<10, 8)
		check(t, err)
		answered := time.Since(begun)
		if s.Reason != "" {
			t.Fatalf("after %v it reads %+v", answered, s)
		}
		within(t, time.Minute, "the turn's end", func() bool { return f.turnOf(t, id, "a") == "" })
		t.Logf("sent after %v, and the turn ended after %v", answered, time.Since(begun))
	}
	check(t, os.WriteFile(filepath.Join(dir, "quit"), nil, 0600))
}

// What an Interrupt reads after each end of its write, and which ones let another
// go for the same turn.
func TestInterruptStates(t *testing.T) {
	p := newInterruptPeer(t)
	p.event(t, p.k, "turn", "t", "")
	turn := p.turnOf(t, p.b.ID, firstLine)
	write := func(id uint64, outcome string) string {
		t.Helper()
		got := p.press(t, turn)
		q := <-p.writes
		line, err := claude.InterruptLine(claude.LineID(p.b.ID, "device", "send/"+testRID(p.n)), false)
		check(t, err)
		if q.Op != "write" || q.Process != p.k.Process || q.ID != id || !bytes.Equal(q.Data, line.Bytes) {
			t.Fatalf("got %s %d: %s", q.Op, q.ID, q.Data)
		}
		p.want(t, got, "sending") // before the write is done
		p.reply <- outcome
		return line.ID
	}
	write(1, "notWritten")
	p.later(t, "done refused not_written")
	line := write(2, "written")
	until(t, "the write", func() bool {
		var out string
		check(t, p.db.DB.QueryRow("SELECT outcome FROM box_inputs WHERE input_id=2").Scan(&out))
		return out == "written"
	})
	p.later(t, "sending")
	p.control(t, p.k, "control_error", line)
	p.later(t, "done failed refused")
	line = write(3, "written")
	p.want(t, p.press(t, turn), "done refused turn_changed") // it can only end the next
	p.n--
	until(t, "the write", func() bool {
		var n int
		check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_inputs WHERE outcome='pending'").Scan(&n))
		return n == 0
	})
	p.control(t, p.k, "control_ok", line)
	p.later(t, "done delivered acknowledged")
	p.n++
	p.want(t, p.press(t, turn), "done refused turn_changed")
	p.exec(t, "UPDATE box_sends SET at=at-10001")
	line = write(4, "written")
	p.event(t, p.k, "result", "t", "")
	p.event(t, p.k, "turn", "u", "")
	p.control(t, p.k, "control_ok", line) // it came too late for its turn
	p.later(t, "done failed turn_changed acknowledged")
	turn = p.turnOf(t, p.b.ID, firstLine)
	write(5, "unknown")
	p.later(t, "done unknown")
}

// Where a plan waits, the mode that the agent left for it goes back in one write
// with the Interrupt. If the agent refuses it, its record goes on to say plan mode.
func TestInterruptPlan(t *testing.T) {
	p := newInterruptPeer(t)
	p.event(t, p.k, "turn", "t", "")
	turn := p.turnOf(t, p.b.ID, firstLine)
	said := func(frames ...string) {
		t.Helper()
		var session string
		check(t, p.db.DB.QueryRow("SELECT session FROM box_starts WHERE process=?", p.k.Process).Scan(&session))
		init := `{"type":"system","subtype":"init","session_id":"` + session + `","permissionMode":"bypassPermissions"}`
		o, err := claude.Decode(claude.Input{Session: session, Stdout: []byte(strings.Join(append([]string{init}, frames...), "\n") + "\n")})
		check(t, err)
		p.exec(t, "UPDATE box_processes SET adapter_version=?,adapter_state=?", o.Version, o.State)
	}
	mode := func() string {
		t.Helper()
		a, err := readAgent(t.Context(), p.db, p.b.ID, firstLine)
		check(t, err)
		return a.Mode
	}
	lines := func(modes ...string) (all []byte, last string) {
		t.Helper()
		key := "send/" + testRID(p.n)
		line, err := claude.InterruptLine(claude.LineID(p.b.ID, "device", key), false)
		check(t, err)
		all = line.Bytes
		for _, m := range modes {
			line, err = claude.ModeLine(claude.LineID(p.b.ID, "device", key+"/mode"), m)
			check(t, err)
			all = append(all, line.Bytes...)
		}
		return all, line.ID
	}
	const plans = `{"type":"system","subtype":"status","permissionMode":"plan"}`
	said(plans)
	if mode() != "plan" {
		t.Fatal("the agent isn't in plan mode")
	}
	got := p.press(t, turn)
	if want, _ := lines(); !bytes.Equal((<-p.writes).Data, want) {
		t.Fatal("more than an Interrupt went to an agent without a plan")
	}
	p.want(t, got, "sending")
	p.reply <- "notWritten"
	p.later(t, "done refused not_written")

	said(plans, `{"type":"control_request","request_id":"`+requestID(1)+`","request":{"subtype":"can_use_tool","tool_name":"ExitPlanMode",`+
		`"tool_use_id":"toolu_1","input":{},"requires_user_interaction":true}}`)
	got = p.press(t, turn)
	want, id := lines("bypassPermissions")
	if q := <-p.writes; !bytes.Equal(q.Data, want) {
		t.Fatalf("got %s, want %s", q.Data, want)
	}
	p.want(t, got, "sending")
	p.reply <- "written"
	p.control(t, p.k, "control_error", id)
	stop, err := claude.InterruptLine(claude.LineID(p.b.ID, "device", "send/"+testRID(p.n)), false)
	check(t, err)
	p.control(t, p.k, "control_ok", stop.ID)
	p.later(t, "done delivered acknowledged")
	if mode() != "plan" {
		t.Error("a refused mode doesn't show")
	}
	said(plans, `{"type":"system","subtype":"status","permissionMode":"bypassPermissions"}`)
	if got := mode(); got != "" {
		t.Errorf("the agent is in mode %q", got)
	}
}

// An Interrupt that ended another turn than the one it names says which messages
// were in it, once that turn's result is in.
func TestInterruptHit(t *testing.T) {
	for name, c := range map[string]struct {
		early  bool   // the answer comes before the named turn's result
		result string // of the next turn
		over   bool   // that comes before the answer too
		hit    bool
	}{"hit": {false, "error_during_execution", false, true}, "ran": {false, "success", false, false},
		"in time": {true, "error_during_execution", false, false}, "over": {false, "error_during_execution", true, false}} {
		t.Run(name, func(t *testing.T) {
			p := newInterruptPeer(t)
			said := func(kind, turn, line, payload string) {
				t.Helper()
				at := p.point(t, p.k)
				e := event{End: at.Stdout + 1, Kind: kind, Turn: turn, Correlation: line, Version: 1, Payload: []byte(payload)}
				check(t, p.observe(t.Context(), p.k, at, prefix{[]byte("x"), []event{e}}, prefix{}, at.decoder))
			}
			// Messages of two devices wait behind turn t, more than a state names.
			var lines, uids []string
			p.paired(t, "other")
			for i, device := range []string{"device", "other", "other", "device", "device", "other"} {
				q := prompt(p.b, p.k)
				q.Device, q.RID, q.Agent = device, testRID(50+i), firstLine
				p.admitted(t, q)
				heads, err := p.holdHeads(t.Context(), p.b)
				check(t, err)
				w, _, err := p.dispatchHeld(t.Context(), heads[0])
				check(t, err)
				check(t, p.settleInput(t.Context(), w, client.Written))
				lines, uids = append(lines, w.LineID), append(uids, promptUID(w.LineID))
			}
			said("turn", "t", "", `{}`)
			got := p.press(t, p.turnOf(t, p.b.ID, firstLine))
			<-p.writes
			p.want(t, got, "sending")
			p.reply <- "written"
			line := claude.LineID(p.b.ID, "device", "send/"+testRID(p.n))
			reads := func() SendState {
				t.Helper()
				s, _, err := ReadSend(t.Context(), p.db, "device", testRID(p.n))
				check(t, err)
				return s
			}
			until(t, "the write", func() bool {
				var n int
				check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_inputs WHERE outcome='pending'").Scan(&n))
				return n == 0
			})
			if c.early {
				said("control_ok", "", line, `{}`)
			}
			said("result", "t", "", `{"error":false,"subtype":"success"}`)
			said("turn", lines[0], "", `{"by":"started"}`)
			for _, l := range lines {
				said("receipt", lines[0], l, `{"state":"started"}`)
			}
			next := func() { said("result", lines[0], "", `{"error":true,"subtype":"`+c.result+`"}`) }
			if c.over {
				next()
			}
			if !c.early {
				said("control_ok", "", line, `{}`)
			}
			before := reads()
			if len(before.Hit) != 0 || (before.Reason == "turn_changed") == c.early {
				t.Fatalf("reads %+v", before)
			}
			if !c.over {
				next()
			}
			after := reads()
			if c.hit != slices.Equal(after.Hit, uids[2:]) || c.hit != (after.Version > before.Version) || !c.hit && after.Hit != nil {
				t.Fatalf("read %+v, then %+v, messages %v", before, after, uids[2:])
			}
		})
	}
}

// Interrupts that no write is saved for.
func TestInterruptRefused(t *testing.T) {
	p := newInterruptPeer(t)
	p.want(t, p.press(t, "t-"+p.k.Job+"-0"), "done refused turn_changed") // idle
	p.event(t, p.k, "turn", "t", "")
	turn := p.turnOf(t, p.b.ID, firstLine)
	p.want(t, p.press(t, "t"), "done refused turn_changed") // the harness's own name for it
	p.exec(t, "UPDATE box_processes SET startup='waiting'")
	if got := p.turnOf(t, p.b.ID, firstLine); got != "" {
		t.Fatalf("lists %q before it is ready", got)
	}
	p.want(t, p.press(t, turn), "done refused turn_changed")
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	if out, err := p.m.send(t.Context(), boxSend{Device: "device", RID: testRID(99), Box: p.b.ID, Agent: firstLine, Kind: "interrupt",
		Run: p.k.Job, Turn: turn, HeldMS: sendMaxHeld + 1}, limits); err != nil || out.Reason != "held_too_long" {
		t.Fatal(out, err)
	}
	// Another write that takes too long. Nothing is saved, so the rid stays free.
	_, release := p.r.inputSlot(p.r.writers, &input{child: p.k})
	begun := time.Now()
	a := <-p.press(t, turn)
	if code, again := SendCode(a.error); code != "busy" || !again || time.Since(begun) < interruptWait {
		t.Fatalf("%+v after %v", a, time.Since(begun))
	}
	release()
	if _, found, err := ReadSend(t.Context(), p.db, "device", testRID(p.n)); found || err != nil || p.requests(t) != 0 {
		t.Fatalf("saved %v, %v", found, err)
	}
	// Output that the hub doesn't get to read.
	end := `{"type":"result"}` + "\n"
	p.unread.Store(&end)
	got := p.press(t, turn)
	if code, _ := SendCode((<-got).error); code != "busy" || p.requests(t) != 0 {
		t.Fatal(code)
	}
	p.r.pause()
	got = p.press(t, turn)
	if code, again := SendCode((<-got).error); code != "box_unavailable" || !again {
		t.Fatal(code)
	}
}

// works is a Claude Code that works on a prompt until it's interrupted, and then
// starts the next that waits.
const works = `
	field() { v=${line#*\"$1\":\"}; v=${v%%\"*}; }
	life() { printf '{"type":"command_lifecycle","command_uuid":"%s","state":"%s","session_id":"%s"}\n' "$1" "$2" "$sid"; }
	next() {
		on=${waiting%% *}; waiting=${waiting#* }
		[ -z "$on" ] || { life $on started; printf '{"type":"system","subtype":"init","session_id":"%s","capabilities":["msg_lifecycle_v1"]}\n' "$sid"; }
	}
	on=; waiting=
	while read -r line; do
		printf '%s\n' "$line" >>"$dir/in"
		case $line in
		*'"subtype":"interrupt"'*)
			field request_id
			printf '{"type":"control_response","response":{"request_id":"%s","subtype":"success"}}\n' "$v"
			[ -z "$on" ] || { echo '{"type":"result","subtype":"error_during_execution","is_error":true}'; next; } ;;
		*)
			field uuid; life $v queued; waiting="$waiting$v "
			[ -n "$on" ] || next ;;
		esac
	done`

// An Interrupt ends one turn and leaves the agent running. A second one of that
// turn doesn't touch the next, and neither does a new hub.
func TestInterruptAgent(t *testing.T) {
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	dir := f.agent(t, id, "a", "sid="+claude.LineID(id, "session", "a")+works)
	until(t, "the agent", func() bool { return f.run(t, id, "a") == "ready open - kept live" })
	f.message(t, "device", id, "a", "one")
	var first, second string
	until(t, "a turn", func() bool { first = f.turnOf(t, id, "a"); return first != "" })
	f.message(t, "device", id, "a", "two")
	until(t, "both messages", func() bool { return len(took(t, dir)) == 2 })
	d, err := f.loadDriver(t.Context(), id, "a")
	check(t, err)
	press := func(turn string) SendState {
		t.Helper()
		s, err := f.m.Send(t.Context(), Send{Device: "device", RID: randomRID(), Box: id, Agent: "a", Kind: "interrupt", Run: d.Job, Turn: turn}, 1<<10, 8)
		check(t, err)
		return s
	}
	sent := press(first)
	if sent.State == "done" && sent.Outcome != "delivered" {
		t.Fatalf("reads %+v", sent)
	}
	for range 3 {
		if s := press(first); s.Reason != "turn_changed" {
			t.Fatalf("again reads %+v", s)
		}
	}
	until(t, "the next turn", func() bool { second = f.turnOf(t, id, "a"); return second != "" && second != first })
	until(t, "the answer", func() bool { return f.appSays(t, "device")[sent.RID].Outcome == "delivered" })
	interrupts := func() int {
		data, err := os.ReadFile(filepath.Join(dir, "in"))
		check(t, err)
		return strings.Count(string(data), `"subtype":"interrupt"`)
	}
	f.hub(t)
	f.opened(t, id)
	if s := press(first); s.Reason != "turn_changed" || interrupts() != 1 || f.turnOf(t, id, "a") != second {
		t.Fatalf("reads %+v, after %d interrupts", s, interrupts())
	}
	press(second)
	until(t, "the last turn's end", func() bool { return f.turnOf(t, id, "a") == "" })
	if got := f.run(t, id, "a"); got != "ready open - kept live" || interrupts() != 2 {
		t.Fatalf("the agent is %s after %d interrupts", got, interrupts())
	}
}

// The same from an agent whose turn ends by itself as the Interrupt comes. The
// next turn ends with it, or goes on until the user ends it on purpose.
func TestInterruptHitAgent(t *testing.T) {
	const late = `field request_id
			if [ -z "$was" ]; then
				was=1; r=$v; echo '{"type":"result","subtype":"success","is_error":false}'; next
				printf '{"type":"control_response","response":{"request_id":"%s","subtype":"success"}}\n' "$r"
				[ -n "$on_purpose" ] || { echo '{"type":"result","subtype":"error_during_execution","is_error":true}'; next; }
				continue
			fi`
	for _, then := range []string{"ends", "is interrupted", "is stopped"} {
		t.Run(then, func(t *testing.T) {
			f := liveFleet(t, 1)
			f.paired(t, "device")
			id := f.ids[0]
			script := "sid=" + claude.LineID(id, "session", "a") + strings.Replace(works, "field request_id", late, 1)
			if then != "ends" {
				script = "on_purpose=1; " + script
			}
			dir := f.agent(t, id, "a", script)
			until(t, "the agent", func() bool { return f.run(t, id, "a") == "ready open - kept live" })
			f.message(t, "device", id, "a", "one")
			var turn, next string
			until(t, "a turn", func() bool { turn = f.turnOf(t, id, "a"); return turn != "" })
			message := f.message(t, "device", id, "a", "two")
			until(t, "both messages", func() bool { return len(took(t, dir)) == 2 })
			d, err := f.loadDriver(t.Context(), id, "a")
			check(t, err)
			press := func(turn string) (rid string) {
				t.Helper()
				rid = randomRID()
				_, err := f.m.Send(t.Context(), Send{Device: "device", RID: rid, Box: id, Agent: "a", Kind: "interrupt", Run: d.Job, Turn: turn}, 1<<10, 8)
				check(t, err)
				return rid
			}
			first, second := press(turn), ""
			until(t, "the answer", func() bool { return f.appSays(t, "device")[first].Reason == "turn_changed" })
			if then != "ends" {
				until(t, "the next turn", func() bool { next = f.turnOf(t, id, "a"); return next != "" && next != turn })
			}
			switch then {
			case "is interrupted":
				second = press(next)
			case "is stopped":
				check(t, f.m.StopAgent(t.Context(), AgentStop{Device: "device", Key: "stop", Box: id, Agent: "a", Run: d.Job}))
			}
			until(t, "the end of the second message's turn", func() bool {
				var n int
				check(t, f.db.DB.QueryRow(`SELECT count(*) FROM box_events e JOIN box_requests r USING(box) WHERE r.hub_id=? AND e.turn=r.line_id
					AND e.kind='result' AND e.decision='applied' AND instr(CAST(e.payload AS TEXT),?)>0`, message, endedEarly).Scan(&n))
				return n == 1
			})
			says := f.appSays(t, "device")
			var hit []string
			if then == "ends" {
				hit = []string{says[f.rid(t, id, message)].PromptUID}
			}
			if s := says[first]; s.Reason != "turn_changed" || !slices.Equal(s.Hit, hit) {
				t.Errorf("reads %+v, want %v", s, hit)
			}
			if s := says[second]; second != "" && (s.Outcome != "delivered" || s.Hit != nil) {
				t.Errorf("the second one reads %+v", s)
			}
		})
	}
}
