package boxes

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/store"
)

const acpCut = "NOCLIP_TEST_ACP_CUT"

// The host relay belongs to the parent. Each worker is a fresh hidden hub
// joining the same child. Kill it with the child waiting at a known boundary.
func TestAgyHubKills(t *testing.T) {
	const id = launch.HostID
	if step := os.Getenv(acpCut); step != "" {
		agyWorker(t, step)
		return
	}
	f := agyFleet(t)
	f.exec(t, `CREATE TEMP TRIGGER cut BEFORE INSERT ON main.box_requests WHEN new.kind='handshake' BEGIN SELECT RAISE(ABORT,'cut'); END`)
	a, dir := f.agyAgent(t, "cuts", thread1, "wait-handshake", "wait-session", "wait-prompt")
	f.opened(t, id)
	closeAgyHub(t, f)
	offerAgy(false)
	f.mu.Lock()
	pid := f.units[id].Process.Pid
	f.mu.Unlock()
	set, err := json.Marshal(f.s.Host.Settings)
	check(t, err)
	self, err := os.Executable()
	check(t, err)
	for _, step := range []string{"handshake", "session", "prompt", "result", "release"} {
		check(t, f.db.Close())
		f.db = nil
		cmd := mortal(exec.Command(self, "-test.run=^TestAgyHubKills$"))
		cmd.Env = append(os.Environ(), acpCut+"="+step, acpCut+"_ROOT="+f.s.RuntimeDir, acpCut+"_DIR="+f.dir,
			acpCut+"_SET="+string(set), acpCut+"_AGENT="+a.Agent, acpCut+"_FOLDER="+dir, fmt.Sprint(acpCut, "_PID=", pid))
		cmd.Stderr = os.Stderr
		out, err := cmd.StdoutPipe()
		check(t, err)
		check(t, cmd.Start())
		reader := bufio.NewReader(out)
		line, err := reader.ReadString('\n')
		if line != step+"\n" || err != nil {
			cmd.Process.Kill()
			rest, _ := io.ReadAll(reader)
			cmd.Wait()
			f.reopen(t)
			t.Fatalf("worker at %s: %q %v", step, line+string(rest), err)
		}
		check(t, cmd.Process.Kill())
		cmd.Wait()
		f.reopen(t)
		if cmd.ProcessState.Exited() {
			t.Fatal("worker ended by itself")
		}
		switch step {
		case "handshake", "session", "prompt":
			check(t, os.WriteFile(dir+"/go-"+step, nil, 0600))
		}
	}
	f.hub(t)
	f.ended(t, id, a.Agent)
	until(t, "Forget", func() bool { return count(t, f.db, "box_processes WHERE forget_state='forgotten'") == 1 })
	if sent := codexSent(t, dir); sent != "initialize session/new session/prompt" {
		t.Error(sent)
	}
	if count(t, f.db, "box_inputs WHERE outcome='written'") != 3 || count(t, f.db, "box_events WHERE kind='result' AND decision='applied'") != 1 {
		t.Fatal("lost or repeated input or result")
	}
}

func agyWorker(t *testing.T, step string) {
	const id = launch.HostID
	root, agent, dir := os.Getenv(acpCut+"_ROOT"), os.Getenv(acpCut+"_AGENT"), os.Getenv(acpCut+"_FOLDER")
	s := Setup{Home: root, RuntimeDir: root, ConfigHome: root, DataHome: root, Unboxed: true}
	check(t, json.Unmarshal([]byte(os.Getenv(acpCut+"_SET")), &s.Settings))
	s.Unit = func(context.Context, string, string) (string, error) { return "run " + os.Getenv(acpCut+"_PID"), nil }
	db, err := store.OpenWithBoxes(os.Getenv(acpCut + "_DIR"))
	check(t, err)
	f := &fleet{m: lockRoot(t, root), fixture: &fixture{records: records{db}}}
	check(t, f.m.Attach(db))
	check(t, f.m.Supervise(t.Context(), s))
	r := f.opened(t, id)
	switch step {
	case "handshake", "session":
		want := map[string]string{"handshake": "initialize", "session": "initialize session/new"}[step]
		until(t, step, func() bool { return codexSent(t, dir) == want })
	case "prompt":
		f.ready(t, id, agent)
		k := f.childOf(t, id, agent)
		// Hold the slot past Write, so no live pass can settle the pending ID.
		r.inputSlot(r.writers, &input{child: k})
		sendAgy(t, f, k, thread1)
	case "result":
		until(t, "result", func() bool { return count(t, db, "box_events WHERE kind='result' AND decision='applied'") == 1 })
	case "release":
		f.stopAgent(t, id, agent)
		f.ended(t, id, agent)
	}
	fmt.Println(step)
	select {}
}

// Leave each saved input with no relay write. Startup fails closed. A
// prompt returns to its hold without leaving the process in a turn.
func TestAgyBeforeWrite(t *testing.T) {
	const id = launch.HostID
	f := agyFleet(t)
	f.exec(t, `CREATE TEMP TRIGGER cut BEFORE INSERT ON main.box_requests
		WHEN new.kind=(SELECT requested_name FROM box_starts WHERE box=new.box AND job=new.job)
		BEGIN SELECT RAISE(ABORT,'cut'); END`)
	h, home := f.agyAgent(t, "handshake", thread1)
	s, session := f.agyAgent(t, "session", thread2)
	a, dir := f.agyAgent(t, "later", thread1)
	f.ready(t, id, a.Agent)
	until(t, "initialize reply", func() bool { return count(t, f.db, "box_events WHERE kind='control_ok'") == 3 })
	closeAgyHub(t, f)
	f.exec(t, "DROP TRIGGER cut")
	saveAgyStep(t, f.fixture, f.childOf(t, id, h.Agent), "handshake")
	saveAgyStep(t, f.fixture, f.childOf(t, id, s.Agent), "session")
	k := f.childOf(t, id, a.Agent)
	w := reserveAgy(t, f.fixture, k, thread1)
	offerAgy(false)
	f.hub(t)
	f.opened(t, id)
	for _, agent := range []StartedAgent{h, s} {
		if got := f.ended(t, id, agent.Agent); got.State != "failed" {
			t.Fatal(got)
		}
	}
	until(t, "prompt on hold", func() bool {
		got, err := loadInput(t.Context(), f.db.DB, k, w.request)
		check(t, err)
		return got.State == "held"
	})
	d, err := f.loadDriver(t.Context(), id, a.Agent)
	if err != nil || d.Turn != "" {
		t.Fatal(d, err)
	}
	f.stopAgent(t, id, a.Agent)
	f.ended(t, id, a.Agent)
	for folder, want := range map[string]string{home: "", session: "initialize", dir: "initialize session/new"} {
		if sent := codexSent(t, folder); sent != want {
			t.Errorf("sent %q, want %q", sent, want)
		}
	}
}
