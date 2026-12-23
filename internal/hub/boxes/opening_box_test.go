package boxes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/store"
)

// talker prints three lines $4 times, some 300 lines a second, and then ends.
// Each twentieth time it ends its turn. It keeps a copy of what it printed.
const talker = `i=0; while [ $i -lt $4 ] && [ ! -e "$1/quit" ] && ` + needed + `; do i=$((i+1))
	if [ $((i%20)) = 1 ]; then
		printf '{"type":"command_lifecycle","command_uuid":"00000000-0000-4000-9000-%012d","state":"started","session_id":"%s"}\n' $i $3
	fi >"$1/$2.part"
	printf '{"type":"assistant","n":%d}\n' $i $i $i >>"$1/$2.part"
	if [ $((i%20)) = 0 ]; then echo '{"type":"result","subtype":"success","is_error":false}'; fi >>"$1/$2.part"
	cat "$1/$2.part" >>"$1/$2.out"; cat "$1/$2.part"; sleep .006; done; : >"$1/$2.done"`

// talkers starts one agent for each count, beside realBox's two.
func (p *outputPeer) talkers(t *testing.T, dir string, counts ...int) (kids []child) {
	t.Helper()
	p.claude(t, p.b, secondLine, 2)
	for i, n := range counts {
		session := fmt.Sprintf("00000000-0000-4000-8000-00000000000%d", i)
		args := []string{"/bin/sh", "-c", talker, "agent", dir, strconv.Itoa(i + 3), session, strconv.Itoa(n)}
		number, err := p.r.client.Start(t.Context(), uint64(i+3), client.Command{Args: args}, func(client.Pending) error { return nil })
		check(t, err)
		kids = append(kids, p.claude(t, p.b, session, uint64(number)))
	}
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	t.Cleanup(func() { // They write to a folder that is about to go.
		check(t, os.WriteFile(filepath.Join(dir, "quit"), nil, 0600))
		for _, k := range kids {
			waitFile(t, filepath.Join(dir, strconv.Itoa(k.Process)+".done"), nil)
		}
	})
	return kids
}

// Five agents print all the time. The box opens at each restart of the hub.
func TestOpenWhileWriting(t *testing.T) {
	p, dir := realBox(t)
	p.talkers(t, dir, 3000, 3000, 3000, 3000, 3000)
	time.Sleep(200 * time.Millisecond)
	var more int
	for i := range 10 {
		p.restart(t)
		var x recoveryResult
		within(t, 2*time.Minute, "the box to open", func() bool {
			x = <-openOne(t.Context(), p.m, p.records)
			return !errors.Is(x.err, context.DeadlineExceeded) // else the machine is busy, and the hub tries again
		})
		if x.err != nil {
			t.Fatalf("opening %d: %v", i, x.err)
		}
		if x.pass.More {
			more++
		}
	}
	t.Logf("%d of 10 openings left output to read", more)
}

const openCut = "NOCLIP_TEST_OPEN"

// openWorker is one life of a hub: it opens the box, writes one prompt and
// reads on until it is killed.
func openWorker(t *testing.T, run string) {
	ctx := t.Context()
	db, err := store.Open(os.Getenv(openCut + "_DIR"))
	check(t, err)
	m := lockRoot(t, os.Getenv(openCut+"_ROOT"))
	check(t, m.Attach(db))
	log, err := os.OpenFile(os.Getenv(openCut+"_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	check(t, err)
	fmt.Println("opening")
	var x recoveryResult
	for again := true; again; {
		x = <-openOne(ctx, m, records{db})
		fmt.Fprintf(log, "%s %v\n", run, x.err)
		// Two agents can end, one in each look. Then the next attempt opens.
		again = errors.Is(x.err, errStale)
	}
	check(t, x.err)
	fmt.Println("answered")
	answered := time.Now()
	written := func() (n int) {
		check(t, db.DB.QueryRow(`SELECT count(*) FROM box_requests r JOIN box_inputs i USING(box,source,request_key)
			WHERE r.kind='message' AND i.outcome='written'`).Scan(&n))
		return n
	}
	before := written()
	r, pass := x.pass.owner, x.pass
	d, err := records{db}.loadDriver(ctx, x.id, secondLine)
	check(t, err)
	go func() {
		k := child{d.startKey, d.Process}
		r.holdPrompt(ctx, k, message(run), blocks())
		last, _ := strconv.Atoi(run)
		for i := range last + 1 { // the ones that earlier lives left come first
			if w, err := loadInput(ctx, db.DB, k, message(strconv.Itoa(i))); err == nil && w.State == "held" {
				r.dispatchPrompt(ctx, w, func(claude.Queue) (bool, error) { return true, nil })
			}
		}
	}()
	for {
		w, err := r.work(ctx, x.b)
		check(t, err)
		pass, err = r.readBox(ctx, w.agents, pass, nil, func(child, claude.Live) {})
		check(t, err)
		if before >= 0 && written() > before {
			fmt.Println("written")
			before = -1
		}
		if before >= 0 && time.Since(answered) > 30*time.Second {
			t.Fatal("no prompt was written")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Kill the hub at random moments while agents write and end: two of three times
// soon after an opening began, else after it. No output and no prompt is lost or doubled.
// Every sixth life is killed only after it wrote a prompt, as a loaded machine
// may not get that far in any other.
func TestOpenKilledHub(t *testing.T) {
	if run := os.Getenv(openCut); run != "" {
		openWorker(t, run)
		return
	}
	seed := rand.Uint64()
	t.Log("seed", seed)
	random := rand.New(rand.NewPCG(seed, 0))
	p, dir := realBox(t)
	kids := p.talkers(t, dir, 600, 600, 100+random.IntN(400), 100+random.IntN(400), 20+random.IntN(200))
	p.m.Close()
	check(t, p.db.Close())
	self, err := os.Executable()
	check(t, err)
	log := filepath.Join(dir, "log")
	for run := range 30 {
		cmd := mortal(exec.Command(self, "-test.run=^TestOpenKilledHub$"))
		cmd.Env = append(os.Environ(), openCut+"="+strconv.Itoa(run), openCut+"_DIR="+p.dir, openCut+"_ROOT="+p.m.runtime, openCut+"_LOG="+log)
		cmd.Stderr = os.Stderr
		started, err := cmd.StdoutPipe()
		check(t, err)
		check(t, cmd.Start())
		wait := "opening\n"
		if run%3 == 0 {
			wait += "answered\n"
		}
		if run%6 == 0 {
			wait += "written\n"
		}
		_, err = io.ReadFull(started, make([]byte, len(wait)))
		check(t, err)
		time.Sleep(time.Duration(random.IntN(150)) * time.Millisecond)
		check(t, cmd.Process.Kill())
		cmd.Wait()
	}
	tries, _ := os.ReadFile(log)
	opened := map[string]bool{}
	for line := range strings.Lines(string(tries)) {
		if run, ok := strings.CutSuffix(line, " <nil>\n"); ok {
			opened[run] = true
		} else if t.Logf("run %s", line); !strings.HasSuffix(line, " changed\n") {
			t.Error("the box refused to open")
		}
	}
	t.Logf("%d of 30 runs opened the box", len(opened))
	for run := range 10 {
		if !opened[strconv.Itoa(3*run)] {
			t.Errorf("run %d didn't open the box", 3*run)
		}
	}

	p.reopen(t)
	p.m = lockRoot(t, p.m.runtime)
	check(t, p.m.Attach(p.db))
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if x := <-openOne(t.Context(), p.m, p.records); x.err != nil && !errors.Is(x.err, errStale) {
			t.Fatal(x.err)
		}
		var left int
		check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_processes WHERE process>2 AND forget_state<>'forgotten'").Scan(&left))
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(left, "agents still run")
		}
	}
	for i, k := range kids {
		out, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(k.Process)+".out"))
		check(t, err)
		want, err := claude.DecodeRead(claude.Input{Session: fmt.Sprintf("00000000-0000-4000-8000-00000000000%d", i), Stdout: out})
		check(t, err)
		var at int
		check(t, p.db.DB.QueryRow("SELECT stdout_consumed FROM box_processes WHERE process=?", k.Process).Scan(&at))
		if at != len(out) {
			t.Errorf("agent %d: read %d of %d bytes", k.Process, at, len(out))
		}
		rows, err := p.db.DB.Query("SELECT end_offset,payload FROM box_events WHERE process=? AND stream='stdout' ORDER BY end_offset,ordinal", k.Process)
		check(t, err)
		n := 0
		for ; rows.Next(); n++ {
			var end int64
			var payload []byte
			check(t, rows.Scan(&end, &payload))
			if n >= len(want.Observations) || end != want.Observations[n].End || !bytes.Equal(payload, want.Observations[n].Payload) {
				t.Fatalf("agent %d: event %d is wrong", k.Process, n)
			}
		}
		check(t, rows.Close())
		if n == 0 || n != len(want.Observations) {
			t.Errorf("agent %d: %d events, want %d", k.Process, n, len(want.Observations))
		}
	}

	// The prompts that count as written are the ones that the agent got.
	var sent, got []string
	rows, err := p.db.DB.Query(`SELECT r.line_id,i.outcome FROM box_requests r JOIN box_inputs i USING(box,source,request_key)
		WHERE r.kind='message' ORDER BY i.input_id`)
	check(t, err)
	for rows.Next() {
		var id string
		var outcome client.Outcome
		check(t, rows.Scan(&id, &outcome))
		if outcome == client.Written {
			sent = append(sent, id)
		} else if outcome != client.NotWritten {
			t.Errorf("prompt %s is %s", id, outcome)
		}
	}
	check(t, rows.Close())
	lines, err := os.ReadFile(filepath.Join(dir, "good"))
	check(t, err)
	for line := range bytes.Lines(lines) {
		var m struct{ UUID string }
		check(t, json.Unmarshal(line, &m))
		got = append(got, m.UUID)
	}
	if len(sent) < 5 || !slices.Equal(sent, got) { // five lives waited for one
		t.Errorf("wrote %d prompts, and the agent got %d", len(sent), len(got))
	}
	t.Logf("%d prompts written", len(sent))
}
