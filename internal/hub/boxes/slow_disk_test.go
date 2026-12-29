package boxes

import (
	"database/sql"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
)

// On a slow disk everything waits for the database, longer than a box may take
// to answer. The box stays open, a message reaches its agent once, and nothing
// that's printed meanwhile is lost or told twice.
func TestSlowDisk(t *testing.T) {
	old := callTimeout
	t.Cleanup(func() { callTimeout = old })
	callTimeout = time.Second

	f := newFleet(t, 1)
	f.hear()
	closed := make(chan string, 100)
	f.m.OnChange(func(b hub.Box) {
		if b.Router == "recovering" && len(f.told(b.Box, "echo")) > 0 {
			closed <- b.Reason
		}
	})
	id := f.ids[0]
	check(t, f.m.SetRunning(t.Context(), id, f.s, true))
	f.exec(t, `INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES('device','d',x'00','a',1,1)`)
	printer := f.agent(t, id, "printer", `n=0; while needed && [ ! -e "$dir/enough" ]; do n=$((n+1)); say $n; sleep .05; done; echo $n >"$dir/total"; cat >/dev/null`)
	echo := f.agent(t, id, "echo", `say ready; while needed && read -r line; do printf '%s\n' "$line" >>"$dir/in"; done`)
	leaver := f.agent(t, id, "leaver", `say ready; wait go`)
	until(t, "all to be ready", func() bool {
		return len(f.told(id, "echo")) > 0 && len(f.told(id, "printer")) > 0 && len(f.told(id, "leaver")) > 0
	})
	var run string
	check(t, f.db.DB.QueryRow("SELECT job FROM box_drivers WHERE box=? AND agent='echo'", id).Scan(&run))
	for range len(closed) { // while it opened
		<-closed
	}

	// Each transaction holds the one connection, as a commit that waits for the disk does.
	slow := func() {
		check(t, f.db.Tx(t.Context(), func(*sql.Conn) error {
			time.Sleep(callTimeout * 3 / 2)
			return nil
		}))
	}
	check(t, os.WriteFile(leaver+"/go", nil, 0600)) // it ends, and is released
	slow()
	sent := attempt(func() error {
		_, err := f.m.Send(t.Context(), Send{Device: "device", RID: randomRID(), Box: id, Agent: "echo", Run: run, Kind: "text", Text: "only-once"}, 1<<10, 10)
		return err
	})
	for range 3 {
		time.Sleep(100 * time.Millisecond)
		slow()
	}
	check(t, receive(t, sent))
	within(t, time.Minute, "the release", func() bool { return slices.Contains(f.told(id, "leaver"), "ended") })
	within(t, time.Minute, "the message", func() bool { return len(heard(t, echo+"/in", "only-once")) > 0 })

	check(t, os.WriteFile(printer+"/enough", nil, 0600))
	within(t, time.Minute, "all that was printed", func() bool {
		total, err := os.ReadFile(printer + "/total")
		return err == nil && slices.ContainsFunc(f.told(id, "printer"), func(s string) bool {
			return strings.Contains(s, `"n":"`+strings.TrimSpace(string(total))+`"`)
		})
	})
	seen := map[string]int{}
	for _, s := range f.told(id, "printer") {
		if strings.Contains(s, `"assistant"`) {
			seen[s]++
			if seen[s] > 1 {
				t.Fatal("told twice:", s)
			}
		}
	}
	total, err := os.ReadFile(printer + "/total")
	check(t, err)
	if strconv.Itoa(len(seen)) != strings.TrimSpace(string(total)) {
		t.Errorf("told %d frames of %s", len(seen), total)
	}
	if n := len(heard(t, echo+"/in", "only-once")); n != 1 {
		t.Error("the agent was given the message", n, "times")
	}
	select {
	case why := <-closed:
		t.Error("the box was closed:", why)
	default:
	}
}

func heard(t *testing.T, path, word string) (lines []string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, word) {
			lines = append(lines, line)
		}
	}
	return lines
}

// Closing an agent's input gives the box its time after the database's.
func TestSlowDiskClose(t *testing.T) {
	_, f, b, l, k, r := stopFixture(t)
	ctx := t.Context()
	stop := endAsync(ctx, r, k, endRequest("drain"))
	c := startPeer(t, l, b.Instance)
	inputFrame(t, c, "close", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{Error: "not yet"}))
	receive(t, stop)
	admit(r)

	held := make(chan struct{})
	slow := attempt(func() error {
		return f.db.Tx(ctx, func(*sql.Conn) error {
			close(held)
			time.Sleep(6 * time.Second) // longer than the box may take
			return nil
		})
	})
	<-held
	result := attempt(func() error { return r.recoverClose(ctx, k) })
	inputFrame(t, c, "close", k, 0, nil)
	check(t, wire.Write(c, wire.Reply{}))
	check(t, receive(t, result))
	check(t, receive(t, slow))
	f.status(t, k, "ready/closed")
}

// An ended agent is released on a disk that takes longer than the box may.
func TestSlowDiskRelease(t *testing.T) {
	old := callTimeout
	t.Cleanup(func() { callTimeout = old })
	callTimeout = time.Second
	p := readyPeer(t)
	admit(p.r)
	proc := drainedProcess()
	prev := p.confirm(t, proc)
	proc.Number = p.k.Process
	proc.Stdout.End, proc.Stderr.End = prev.seen[p.k].Stdout.End, prev.seen[p.k].Stderr.End
	ch := attempt(func() error { return p.m.live(p.r, prev, nil) })

	listed(t, p.watch, proc)
	inputFrame(t, p.c, "forget", p.k, 0, nil)
	// What's left to save after the box's answer waits for the database.
	held := make(chan struct{})
	slow := attempt(func() error {
		return p.db.Tx(t.Context(), func(*sql.Conn) error {
			close(held)
			time.Sleep(callTimeout * 3 / 2)
			return nil
		})
	})
	<-held
	check(t, wire.Write(p.c, wire.Reply{}))
	check(t, receive(t, slow))
	until(t, "the release", func() bool {
		var state string
		check(t, p.db.DB.QueryRow("SELECT forget_state FROM box_processes WHERE process=?", p.k.Process).Scan(&state))
		return state == "forgotten"
	})
	if p.r.closedNow() {
		t.Error("the box was closed")
	}
	p.m.Close()
	receive(t, ch)
}
