package boxes

import (
	"context"
	"database/sql"
	"encoding/hex"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
)

const deliveryCut = "NOCLIP_TEST_DELIVERY"

// takes is a Claude Code that writes down each line it's sent, says that it's
// queued and started, and works on it for a moment.
func takes(box, name string) string {
	return `sid=` + claude.LineID(box, "session", name) + `
	life() { printf '{"type":"command_lifecycle","command_uuid":"%s","state":"%s","session_id":"%s"}\n' "$id" "$1" "$sid"; }
	while read -r line; do
		printf '%s\n' "$line" >>"$dir/in"
		id=${line##*\"uuid\":\"}; id=${id%%\"*}
		life queued; life started
		printf '{"type":"system","subtype":"init","session_id":"%s","capabilities":["msg_lifecycle_v1"]}\n' "$sid"
		say 1; sleep .01; say 2
		echo '{"type":"result","subtype":"success","is_error":false}'
	done`
}

// took lists the messages an agent was sent, in order.
func took(t *testing.T, dir string) (lines []string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "in"))
	check(t, err)
	for line := range strings.Lines(string(data)) {
		if _, id, ok := strings.Cut(line, `"uuid":"`); ok {
			lines = append(lines, id[:36])
		}
	}
	return lines
}

// message sends an agent one from the app.
func (f *fleet) message(t *testing.T, device, box, agent, text string) (id uint64) {
	t.Helper()
	var run string
	check(t, f.db.DB.QueryRow("SELECT job FROM box_drivers WHERE box=? AND agent=?", box, agent).Scan(&run))
	q := Send{Device: device, RID: randomRID(), Box: box, Agent: agent, Kind: "text", Run: run, Text: text}
	out, err := f.m.Send(t.Context(), q, 1<<20, 8)
	check(t, err)
	if out.State == "done" && out.Outcome == "refused" || out.RID != q.RID || out.PromptUID == "" {
		t.Fatalf("reads %+v", out)
	}
	again, err := f.m.Send(t.Context(), q, 1<<20, 8)
	check(t, err)
	if again.Version < out.Version || again.PromptUID != out.PromptUID {
		t.Fatalf("a retry reads %+v, was %+v", again, out)
	}
	check(t, f.db.DB.QueryRow("SELECT hub_id FROM box_sends WHERE device_id=? AND rid=?", device, q.RID).Scan(&id))
	return id
}

func randomRID() string {
	var b [32]byte
	for i := range b {
		b[i] = byte(rand.Int())
	}
	return "b" + hex.EncodeToString(b[:])
}

// says is what the records say of a message.
func (f *fleet) says(t *testing.T, box string, id uint64) (got string) {
	t.Helper()
	check(t, f.db.DB.QueryRow(`SELECT r.state||' '||coalesce(i.outcome,'-')||' '||coalesce(m.reason,'-') FROM box_requests r
		JOIN box_sends m USING(box,hub_id) LEFT JOIN box_inputs i USING(box,source,request_key)
		WHERE r.box=? AND r.hub_id=?`, box, id).Scan(&got))
	return got
}

// appSays is what the app is told about each of a device's messages, by rid.
func (f *fleet) appSays(t *testing.T, device string) map[string]SendState {
	t.Helper()
	all, err := SendsSince(t.Context(), f.db, device, 0, 1<<20)
	check(t, err)
	told := make(map[string]SendState)
	for _, s := range all {
		told[s.RID] = s
	}
	return told
}

// The steps of delivery that a killed hub can leave behind.
var deliverySteps = map[string]string{
	"held":     "SELECT count(*) FROM box_requests WHERE state='held'",
	"writing":  "SELECT count(*) FROM box_inputs WHERE outcome='pending' AND request_key GLOB 'send/*'",
	"written":  "SELECT count(*) FROM box_inputs WHERE outcome='written' AND request_key GLOB 'send/*'",
	"receipts": "SELECT count(*) FROM box_events WHERE kind='receipt'",
}

// dyingWorker is a hub that acts on its boxes, and kills itself as soon as a step
// is reached once more.
func dyingWorker(t *testing.T, all map[string]string, act func(db *sql.DB, m *Manager, id string)) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(os.Getenv(superviseCut+"_DIR"), "hub.db")+"?mode=ro&_pragma=busy_timeout(5000)")
	check(t, err)
	var steps []string
	for step := range all {
		steps = append(steps, step, "writing") // the shortest one
	}
	step := all[steps[rand.IntN(len(steps))]]
	var die sync.Once
	superviseWorker(t, func(m *Manager, id string, _ Setup) {
		go die.Do(func() {
			time.Sleep(rand.N(300 * time.Millisecond))
			for was, n := 1<<30, 0; ; was = n {
				if db.QueryRow(step).Scan(&n) == nil && n > was {
					time.Sleep(rand.N(200 * time.Microsecond))
					syscall.Kill(os.Getpid(), syscall.SIGKILL)
				}
			}
		})
		act(db, m, id)
	})
}

func deliveryWorker(t *testing.T) {
	dyingWorker(t, deliverySteps, func(db *sql.DB, m *Manager, id string) {
		s := boxSend{Device: "device", RID: randomRID(), Box: id, Kind: "text", Text: "hello"}
		if db.QueryRow("SELECT agent,job FROM box_drivers WHERE box=? ORDER BY random() LIMIT 1", id).Scan(&s.Agent, &s.Run) == nil {
			m.send(context.Background(), s, limits)
		}
	})
}

// Kill the hub at every step of delivery. The boxes and their agents live on, so
// each saved message arrives, once and in order.
func TestDeliveryKilledHub(t *testing.T) {
	if os.Getenv(superviseCut) != "" {
		deliveryWorker(t)
		return
	}
	f := liveFleet(t, 3)
	f.paired(t, "device")
	dirs := make(map[string]string)
	for _, id := range f.ids {
		for _, name := range []string{"a", "b"} {
			dirs[id+" "+name] = f.agent(t, id, name, takes(id, name))
		}
	}
	for _, id := range f.ids {
		until(t, "the agents", func() bool {
			return f.run(t, id, "a") == "ready open - kept live" && f.run(t, id, "b") == "ready open - kept live"
		})
	}
	type look struct {
		SendState
		step string
	}
	seen, steps := map[string]look{}, map[string]int{}
	cuts := map[string]map[int64]bool{} // by agent, its lines that a hub saved and didn't write
	last := map[string]int64{}          // by message, the latest of them
	f.killed(t, func(hubs int) time.Duration {
		time.Sleep(30 * time.Millisecond) // for the agents to read what they have
		told := f.appSays(t, "device")
		rows, err := f.db.DB.Query(`SELECT m.rid,m.version,r.state||' '||coalesce(i.outcome,'')||' '||coalesce(m.reason,''),
			coalesce(i.input_id,0),r.line_id,r.box||' '||m.agent
			FROM box_sends m JOIN box_requests r USING(box,hub_id) LEFT JOIN box_inputs i USING(box,source,request_key)`)
		check(t, err)
		defer rows.Close()
		versions, here := map[int64]bool{}, map[string]bool{}
		for rows.Next() {
			var rid, line, agent string
			var now look
			var input, version int64
			check(t, rows.Scan(&rid, &version, &now.step, &input, &line, &agent))
			now.SendState = told[rid]
			if now.Version != version {
				t.Errorf("%s has version %d and reads %+v", rid, version, now)
			}
			if was := seen[rid]; versions[version] || version < was.Version || version == was.Version && !reflect.DeepEqual(now, was) {
				t.Errorf("%s says %+v, and said %+v", rid, now, was)
			}
			seen[rid], versions[version] = now, true
			step := now.step
			if strings.HasPrefix(step, "dispatched pending") {
				step = "saved and written"
				if !strings.Contains(strings.Join(took(t, dirs[agent]), " "), line) {
					step = "saved, not written"
					if cuts[agent] == nil {
						cuts[agent] = map[int64]bool{}
					}
					cuts[agent][input], last[rid] = true, input
				}
			}
			here[step] = true
		}
		check(t, rows.Err())
		for step := range here {
			steps[step]++
		}
		if hubs == 200 || hubs >= 40 && steps["saved, not written"] > 2 && steps["saved and written"] > 2 {
			return 0
		}
		return 1500 * time.Millisecond // most kill themselves before
	})
	f.hub(t)
	until(t, "every message to go", func() bool {
		var n int
		check(t, f.db.DB.QueryRow(`SELECT count(*) FROM box_requests LEFT JOIN box_inputs USING(box,source,request_key)
			WHERE state='held' OR outcome='pending'`).Scan(&n))
		return n == 0
	})
	all := 0
	for agent, dir := range dirs {
		box, name, _ := strings.Cut(agent, " ")
		var want []string
		rows, err := f.db.DB.Query(`SELECT m.rid,r.line_id,r.state||' '||coalesce(i.outcome,'')||' '||coalesce(m.reason,'')
			FROM box_sends m JOIN box_requests r USING(box,hub_id) LEFT JOIN box_inputs i USING(box,source,request_key)
			WHERE m.box=? AND m.agent=? ORDER BY m.hub_id`, box, name)
		check(t, err)
		for rows.Next() {
			var rid, line, says string
			check(t, rows.Scan(&rid, &line, &says))
			delete(seen, rid)
			if says == "dispatched written " {
				want = append(want, line)
				continue
			}
			row := 0 // of cut lines, up to this message's last, whichever message they were
			for n := last[rid]; cuts[agent][n]; n-- {
				row++
			}
			if says != "discarded  not_written" || row < maxCuts {
				t.Errorf("%s reads %q after %d cuts in a row", rid, says, row)
			}
		}
		check(t, rows.Err())
		until(t, "the last message", func() bool { return len(took(t, dir)) >= len(want) })
		if got := took(t, dir); !reflect.DeepEqual(got, want) {
			t.Errorf("%s was sent %d messages, want %d:\n%q\n%q", agent, len(got), len(want), got, want)
		}
		all += len(want)
	}
	for rid, was := range seen {
		t.Errorf("%s has no record, and read %+v", rid, was)
	}
	until(t, "the app to be told of both receipts", func() bool {
		n := 0
		for _, s := range f.appSays(t, "device") {
			if s.Outcome == "delivered" && reflect.DeepEqual(s.Receipt, []string{"acknowledged", "started"}) {
				n++
			}
		}
		return n == all
	})
	t.Logf("%d messages, killed after %v", all, steps)
	for _, step := range []string{"held  ", "saved, not written", "saved and written", "dispatched written "} {
		if steps[step] == 0 {
			t.Errorf("never killed after %q", step)
		}
	}
	if all < 30 {
		t.Errorf("only %d messages", all)
	}
}

// A run that ends while a message is being written leaves nobody waiting: that
// one may have arrived in part, and those behind it never went.
func TestDeliveryRunEnds(t *testing.T) {
	for _, end := range []string{"stop", "box"} {
		t.Run(end, func(t *testing.T) {
			f := liveFleet(t, 1)
			f.paired(t, "device")
			id := f.ids[0]
			dir := f.agent(t, id, "a", "wait quit")
			until(t, "the agent", func() bool { return f.run(t, id, "a") == "ready open - kept live" })
			open := f.message(t, "device", id, "a", strings.Repeat("x", 100<<10)) // more than a pipe holds
			until(t, "the write", func() bool { return f.says(t, id, open) == "dispatched pending -" })
			held := f.message(t, "device", id, "a", "behind")
			time.Sleep(200 * time.Millisecond)
			if got := f.says(t, id, held); got != "held - -" {
				t.Fatal("the next one reads", got)
			}
			if end == "box" {
				check(t, f.m.SetRunning(t.Context(), id, f.s, false))
			} else {
				d, err := f.loadDriver(t.Context(), id, "a")
				check(t, err)
				_, err = f.opened(t, id).stopInput(t.Context(), child{d.startKey, d.Process}, endRequest("stop"))
				check(t, err)
			}
			until(t, "the messages to end", func() bool {
				return f.says(t, id, open) == "dispatched unknown -" && f.says(t, id, held) == "discarded - agent_gone"
			})
			if got := took(t, dir); len(got) != 0 {
				t.Error("was sent", got)
			}
		})
	}
}

// An agent that ends by itself never said that it had its message. That one is
// unconfirmed then, and the one behind it never went. In the same box, a message
// to an agent that goes on stays as it was.
func TestDeliveryAgentEnds(t *testing.T) {
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	dir := f.agent(t, id, "a", `read -r line; printf '%s\n' "$line" >>"$dir/in"; wait go`)
	f.agent(t, id, "b", "wait quit")
	until(t, "the agents", func() bool {
		return f.run(t, id, "a") == "ready open - kept live" && f.run(t, id, "b") == "ready open - kept live"
	})
	quiet, behind := f.message(t, "device", id, "a", "1"), f.message(t, "device", id, "a", "2")
	other := f.message(t, "device", id, "b", "1")
	reads := func(message uint64) SendState {
		t.Helper()
		var rid string
		check(t, f.db.DB.QueryRow("SELECT rid FROM box_sends WHERE box=? AND hub_id=?", id, message).Scan(&rid))
		s, ok, err := ReadSend(t.Context(), f.db, "device", rid)
		check(t, err)
		if !ok {
			t.Fatal("no message", message)
		}
		return s
	}
	until(t, "both writes", func() bool {
		return f.says(t, id, quiet) == "dispatched written -" && f.says(t, id, other) == "dispatched written -"
	})
	before, stays := reads(quiet), reads(other)
	if before.State != "sending" || reads(behind).State != "queued" {
		t.Fatalf("reads %+v, and behind it %+v", before, reads(behind))
	}
	check(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0600))
	until(t, "the run to end", func() bool { return reads(quiet).State == "done" })
	if s := reads(quiet); s.Outcome != "unconfirmed" || s.Reason != "" || s.Version <= before.Version {
		t.Errorf("reads %+v, was %+v", s, before)
	}
	if s := reads(behind); s.Outcome != "refused" || s.Reason != "agent_gone" {
		t.Errorf("the one behind reads %+v", s)
	}
	if s := reads(other); !reflect.DeepEqual(s, stays) {
		t.Errorf("the other agent's reads %+v, was %+v", s, stays)
	}
}

// An agent took its message while no hub ran, and said so behind more output
// than opening the box reads. That still counts for the message, also when the
// agent has ended since.
func TestDeliveryBacklog(t *testing.T) {
	for _, then := range []string{"ends", "goes on"} {
		t.Run(then, func(t *testing.T) {
			f := liveFleet(t, 1)
			f.paired(t, "device")
			id := f.ids[0]
			script := `read -r line; printf '%s\n' "$line" >>"$dir/in"; wait go
				i=0; while [ $i -lt 60 ]; do i=$((i+1)); printf '{"type":"assistant","n":"%s"}\n' "$long"; done
				uuid=${line##*\"uuid\":\"}; uuid=${uuid%%\"*}
				for state in queued started; do
					printf '{"type":"command_lifecycle","command_uuid":"%s","state":"%s","session_id":"` + claude.LineID(id, "session", "a") + `"}\n' "$uuid" $state
				done
				echo '{"type":"result","subtype":"success","is_error":false}'; : >"$dir/said"; `
			script = `long=$(head -c 50000 /dev/zero | tr '\0' x); ` + script
			if then == "goes on" {
				script += takes(id, "a")
			}
			dir := f.agent(t, id, "a", script)
			until(t, "the agent", func() bool { return f.run(t, id, "a") == "ready open - kept live" })
			first := f.message(t, "device", id, "a", "1")
			until(t, "the write", func() bool { return f.says(t, id, first) == "dispatched written -" })
			f.message(t, "device", id, "a", "2")
			f.m.Bar()
			if !f.m.Close() {
				t.Fatal("a box call is left")
			}
			f.m = nil
			check(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0600))
			until(t, "the agent's output", func() bool { _, err := os.Stat(filepath.Join(dir, "said")); return err == nil })
			f.hub(t)
			f.opened(t, id)
			var read int64
			check(t, f.db.DB.QueryRow("SELECT stdout_consumed FROM box_processes").Scan(&read))
			t.Logf("opened after %d bytes", read)
			var seen []string // what the first message read, one after the other
			until(t, "both messages", func() bool {
				all, err := SendsSince(t.Context(), f.db, "device", 0, 10)
				check(t, err)
				open := 0
				for _, s := range all {
					if s.State != "done" {
						open++
					}
					if s.RID != f.rid(t, id, first) {
						continue
					}
					now := strings.TrimSpace(strings.Join(append([]string{s.State, s.Outcome}, s.Receipt...), " "))
					if len(seen) == 0 || seen[len(seen)-1] != now {
						seen = append(seen, now)
					}
				}
				return open == 0
			})
			if len(seen) == 0 || seen[len(seen)-1] != "done delivered acknowledged started" {
				t.Errorf("the first one read %q", seen)
			}
			for _, now := range seen {
				if now != "sending" && !strings.HasPrefix(now, "done delivered") {
					t.Errorf("it read %q on the way: %q", now, seen)
				}
			}
			second, arrived := "discarded - agent_gone", 1
			if then == "goes on" {
				second, arrived = "dispatched written -", 2
			}
			if got := f.says(t, id, first+1); got != second {
				t.Errorf("the second one reads %q, want %q", got, second)
			}
			if got := took(t, dir); len(got) != arrived {
				t.Errorf("was sent %d messages, want %d", len(got), arrived)
			}
		})
	}
}

// rid is the app's name for a message.
func (f *fleet) rid(t *testing.T, box string, message uint64) (rid string) {
	t.Helper()
	check(t, f.db.DB.QueryRow("SELECT rid FROM box_sends WHERE box=? AND hub_id=?", box, message).Scan(&rid))
	return rid
}

// A message that was saved and can't be read back isn't called "not saved". The
// same post then finds it.
func TestSendUnread(t *testing.T) {
	f := liveFleet(t, 1)
	f.paired(t, "device")
	id := f.ids[0]
	dir := f.agent(t, id, "a", takes(id, "a"))
	until(t, "the agent", func() bool { return f.run(t, id, "a") == "ready open - kept live" })
	q := Send{Device: "device", RID: randomRID(), Box: id, Agent: "a", Kind: "text", Text: "hello"}
	check(t, f.db.DB.QueryRow("SELECT job FROM box_drivers WHERE box=? AND agent='a'", id).Scan(&q.Run))
	f.exec(t, `CREATE TEMP TRIGGER unread AFTER INSERT ON box_sends BEGIN
		UPDATE box_requests SET state='dispatched' WHERE box=NEW.box AND hub_id=NEW.hub_id; END`)
	_, err := f.m.Send(t.Context(), q, 1<<10, 8)
	if code, again := SendCode(err); err == nil || code != "internal" || again {
		t.Fatal(err, code, again)
	}
	f.exec(t, "DROP TRIGGER unread; UPDATE box_requests SET state='held' WHERE request_key GLOB 'send/*'")
	s, err := f.m.Send(t.Context(), q, 1<<10, 8)
	check(t, err)
	if s.RID != q.RID || s.Version == 0 {
		t.Fatalf("reads %+v", s)
	}
	until(t, "the message", func() bool { return len(took(t, dir)) == 1 })
}

// A message that waits for a new run ends with it when the run never starts,
// also when nobody can tell. None is dropped while the start is pending.
func TestDeliveryStartFails(t *testing.T) {
	for _, end := range []string{"notStarted", "unknown", "box"} {
		f, ctx := newFixture(t), t.Context()
		f.paired(t, "device")
		b := f.live(t, "i")
		i := startIntent{Source: "device", Key: "start", Kind: "agent", Agent: "one", Harness: "claude", Operation: "create"}
		s := f.plan(t, b, i, 1)
		s.Session, s.Starter, s.SnapshotPolicy, s.StockVersion = firstLine, "owner", "default", 1
		s.Resolved = startChoices{Folder: "/work", Mode: "mode", Model: "default"}
		check(t, f.saveStart(ctx, s, s.Pending))
		check(t, f.db.Tx(ctx, func(c *sql.Conn) error {
			w := input{child: child{startKey: s.startKey}, request: request{Source: "device", Key: "send/" + rid, Kind: "message"},
				inputLine: inputLine{LineID: firstLine, LineVersion: "v", Body: []byte("{}\n")}, LineBytes: 3, State: "held", digest: promptDigest(nil)}
			if err := insertRequest(ctx, c, &w); err != nil {
				return err
			}
			version, err := store.Version(ctx, c)
			if err != nil {
				return err
			}
			_, err = c.ExecContext(ctx, `INSERT INTO box_sends(device_id,rid,req_sha,box,agent,kind,hub_id,accepted_at,at,version)
				VALUES('device',?,?,?,'one','message',?,1,1,?)`, rid, w.digest, b.ID, w.HubID, version)
			return err
		}))
		reads := func(want string) {
			t.Helper()
			var got string
			check(t, f.db.DB.QueryRow(`SELECT state||' '||coalesce(reason,'-')||' '||(body IS NOT NULL)||' '||(version>1)
				FROM box_sends JOIN box_requests USING(box,hub_id)`).Scan(&got))
			if got != want {
				t.Fatalf("%s reads %q, want %q", end, got, want)
			}
		}
		check(t, f.dropHolds(ctx, b.ID))
		reads("held - 1 0")
		if end == "box" {
			check(t, f.ended(ctx, b, "exited", false))
		} else {
			check(t, f.settleStart(ctx, s.startKey, end, 0))
		}
		reads("discarded not_written 0 1")
	}
}

// A message waits until the agent has said it has the one before. One from a
// device that was unpaired never goes, nor does one to an agent that noclip
// can't follow any more.
func TestDeliveryDrops(t *testing.T) {
	f := liveFleet(t, 1)
	id := f.ids[0]
	f.paired(t, "device")
	f.paired(t, "gone")
	a := f.agent(t, id, "a", "wait go; "+takes(id, "a"))
	b := f.agent(t, id, "b", "wait go; echo nonsense; wait quit")
	until(t, "the agents", func() bool {
		return f.run(t, id, "a") == "ready open - kept live" && f.run(t, id, "b") == "ready open - kept live"
	})
	first, second := f.message(t, "device", id, "a", "1"), f.message(t, "device", id, "a", "2")
	third, fourth := f.message(t, "gone", id, "a", "3"), f.message(t, "device", id, "a", "4")
	d, err := f.loadDriver(t.Context(), id, "a")
	check(t, err)
	_, err = f.opened(t, id).holdPrompt(t.Context(), child{d.startKey, d.Process}, request{Source: "agent:b", Key: "1", Kind: "message"}, blocks())
	check(t, err) // no device sent this one
	other, lost := f.message(t, "device", id, "b", "1"), f.message(t, "device", id, "b", "2")
	f.exec(t, "UPDATE devices SET revoked_at=1 WHERE id='gone'")
	reads := func(id uint64, want string) {
		t.Helper()
		until(t, want, func() bool { return f.says(t, f.ids[0], id) == want })
	}
	reads(first, "dispatched written -")
	reads(other, "dispatched written -")
	reads(third, "discarded - device_revoked")
	reads(second, "held - -")
	reads(lost, "held - -")
	check(t, os.WriteFile(filepath.Join(a, "go"), nil, 0600))
	check(t, os.WriteFile(filepath.Join(b, "go"), nil, 0600))
	reads(second, "dispatched written -")
	reads(fourth, "dispatched written -")
	reads(lost, "discarded - agent_suspended")
	until(t, "four messages", func() bool { return len(took(t, a)) == 4 })
}

// Nothing of a message was written, so it waits again, before the later one.
// Unless its run takes no more input, or it was cut off too often.
func TestDeliveryNotWritten(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	f.paired(t, "device")
	b, k := f.claudeAgent(t)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	b = f.want(t, b.ID, "running", 1, 1, "i")
	send := func(n int) sendRecord {
		s := prompt(b, k)
		s.RID = testRID(n)
		return f.admitted(t, s)
	}
	cut := func(id uint64, stopped bool) (state string) {
		t.Helper()
		heads, err := f.holdHeads(ctx, b)
		check(t, err)
		if len(heads) != 1 || heads[0].HubID != id {
			t.Fatalf("heads %+v, want %d", heads, id)
		}
		w, sent, err := f.dispatchHeld(ctx, heads[0])
		check(t, err)
		if !sent {
			t.Fatal("not sent")
		}
		var before, after, accepted, at int64
		check(t, f.db.DB.QueryRow("SELECT version,accepted_at FROM box_sends WHERE hub_id=?", id).Scan(&before, &accepted))
		check(t, f.finishInput(ctx, w, client.NotWritten, false, stopped))
		check(t, f.db.DB.QueryRow(`SELECT state||' '||coalesce(reason,'-')||' '||(body IS NOT NULL),version,accepted_at
			FROM box_sends JOIN box_requests USING(box,hub_id) WHERE hub_id=?`, id).Scan(&state, &after, &at))
		if after <= before || at != accepted {
			t.Errorf("version %d, was %d; accepted at %d, was %d", after, before, at, accepted)
		}
		return state
	}
	reads := func(got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("reads %q, want %q", got, want)
		}
	}
	first, second := send(1).HubID, send(2).HubID
	for range maxCuts - 1 {
		reads(cut(first, false), "held - 1")
	}
	heads, err := f.holdHeads(ctx, b)
	check(t, err)
	w, _, err := f.dispatchHeld(ctx, heads[0])
	check(t, err)
	check(t, f.settleInput(ctx, w, client.Written))
	for range maxCuts - 1 { // counted anew after one that went
		reads(cut(second, false), "held - 1")
	}
	reads(cut(second, false), "discarded not_written 0")
	reads(cut(send(3).HubID, true), "discarded agent_gone 0")

	// Only a message goes back. A refusal, say, is tried again under a new key.
	refusal := input{child: k, request: request{Source: "hub", Key: "refuse", Kind: "refuse"},
		inputLine: inputLine{LineID: secondLine, LineVersion: "v", Body: []byte("{}\n")}, LineBytes: 3}
	refusal, _, err = f.recordInput(ctx, refusal, false)
	check(t, err)
	check(t, f.settleInput(ctx, refusal, client.NotWritten))
	if got, err := loadInput(ctx, f.db.DB, k, refusal.request); err != nil || got.State != "dispatched" || got.Outcome != client.NotWritten || got.Body != nil {
		t.Fatalf("a refusal that wasn't written: %+v %v", got, err)
	}

	// The user stops the agent, or its output can't be followed, during the write.
	for i, c := range [][2]string{
		{"agent_suspended", "INSERT INTO box_stream_ranges SELECT box,instance,process,'stdout','fault',0,NULL,'x','' FROM box_processes"},
		{"agent_gone", "DELETE FROM box_stream_ranges; UPDATE box_processes SET input_state='closing'"},
	} {
		f.exec(t, "DELETE FROM box_stream_ranges")
		id := send(4 + i).HubID
		f.exec(t, "CREATE TRIGGER during AFTER INSERT ON box_inputs BEGIN "+c[1]+"; END")
		reads(cut(id, false), "discarded "+c[0]+" 0")
		f.exec(t, "DROP TRIGGER during")
	}
}

// An agent that doesn't read leaves a write open when the hub goes away. The
// next hub opens the box for the others all the same, and learns of that write
// when the agent reads again, or ends.
func TestDeliveryHungAgent(t *testing.T) {
	for _, end := range []string{"reads", "stop"} {
		t.Run(end, func(t *testing.T) {
			f := liveFleet(t, 1)
			f.paired(t, "device")
			id := f.ids[0]
			hung, good := f.agent(t, id, "a", "wait go; "+takes(id, "a")), f.agent(t, id, "b", takes(id, "b"))
			until(t, "the agents", func() bool {
				return f.run(t, id, "a") == "ready open - kept live" && f.run(t, id, "b") == "ready open - kept live"
			})
			open := f.message(t, "device", id, "a", strings.Repeat("x", 100<<10))
			until(t, "the write", func() bool { return f.says(t, id, open) == "dispatched pending -" })
			behind := f.message(t, "device", id, "a", "behind")
			for range 2 {
				begun := time.Now()
				f.hub(t)
				f.opened(t, id)
				if took := time.Since(begun); took > 10*time.Second {
					t.Fatal("opened after", took)
				}
				other := f.message(t, "device", id, "b", "hello")
				until(t, "the other agent's", func() bool { return f.says(t, id, other) == "dispatched written -" })
			}
			if got := f.says(t, id, open) + ", " + f.says(t, id, behind); got != "dispatched pending -, held - -" {
				t.Fatal("reads", got)
			}
			want := "dispatched written -, dispatched written -"
			if end == "stop" {
				want = "dispatched unknown -, discarded - agent_gone"
				d, err := f.loadDriver(t.Context(), id, "a")
				check(t, err)
				_, err = f.opened(t, id).stopInput(t.Context(), child{d.startKey, d.Process}, endRequest("stop"))
				check(t, err)
			} else {
				check(t, os.WriteFile(filepath.Join(hung, "go"), nil, 0600))
			}
			until(t, want, func() bool { return f.says(t, id, open)+", "+f.says(t, id, behind) == want })
			if end == "reads" {
				until(t, "both messages", func() bool { return len(took(t, hung)) == 2 })
			}
			if n := len(took(t, good)); n != 2 {
				t.Errorf("the other agent was sent %d messages", n)
			}
		})
	}
}
