package boxes

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/store"
)

const startCut = "NOCLIP_TEST_START"

// The hub ends, or is killed, once it has saved a start and before it answers.
// The app sends the same request again and gets that agent, and there is no
// other.
func TestStartAgentHubEnds(t *testing.T) {
	if os.Getenv(startCut+"_ROOT") != "" {
		startingHub(t)
		return
	}
	for _, how := range []string{"ends", "killed"} {
		t.Run(how, func(t *testing.T) {
			f := newFleet(t, 1)
			cli := filepath.Join(f.s.Home, ".local/bin/claude")
			check(t, os.MkdirAll(filepath.Dir(cli), 0700))
			check(t, os.WriteFile(cli, []byte("#!/bin/sh\nexec /bin/cat >/dev/null\n"), 0700))
			q := creation()
			q.Key, q.Harnesses = "Claude-1", []string{"claude"}
			made, err := f.m.Create(t.Context(), q, f.s)
			check(t, err)
			f.ids = append(f.ids, made.ID)
			check(t, f.m.SetRunning(t.Context(), made.ID, f.s, true))
			f.opened(t, made.ID)
			f.mu.Lock()
			box := f.units[made.ID].Process.Pid
			f.mu.Unlock()
			var told *StartedAgent // what the hub that ended would have answered

			if how == "ends" {
				// The first start leaves a connection, so the second is saved
				// before the box, now frozen, has to say anything.
				_, err = f.m.StartAgent(t.Context(), f.s, cutAsk(made.ID, "one"))
				check(t, err)
				check(t, syscall.Kill(box, syscall.SIGSTOP))
				var got StartedAgent
				done := make(chan error)
				go func() {
					var err error
					got, err = f.m.StartAgent(context.Background(), f.s, cutAsk(made.ID, "two"))
					done <- err
				}()
				until(t, "the start to be saved", func() bool { return count(t, f.db, "box_starts") == 2 })
				// The same request from a second tab, waiting its turn.
				var again StartedAgent
				repeated := make(chan error)
				go func() {
					var err error
					again, err = f.m.StartAgent(context.Background(), f.s, cutAsk(made.ID, "two"))
					repeated <- err
				}()
				time.Sleep(200 * time.Millisecond)
				f.m.Bar()
				// One that arrives now is too late to be looked up.
				if _, err := f.m.StartAgent(t.Context(), f.s, cutAsk(made.ID, "two")); !errors.Is(err, ErrUnknown) {
					t.Fatal(err)
				}
				if !f.m.Close() {
					t.Fatal("shutdown left a box call behind")
				}
				check(t, <-done)
				check(t, <-repeated)
				if got != again {
					t.Fatal("answered", got, "and", again)
				}
				told, f.m = &got, nil
			} else {
				f.m.Close()
				f.m = nil
				check(t, f.db.Close())
				f.db = nil
				set, err := json.Marshal(f.s.Settings)
				check(t, err)
				self, err := os.Executable()
				check(t, err)
				hub := mortal(exec.Command(self, "-test.run=^TestStartAgentHubEnds$"))
				hub.Env = append(os.Environ(), startCut+"_ROOT="+f.s.RuntimeDir, startCut+"_DIR="+f.dir,
					startCut+"_SET="+string(set), startCut+"_BOX="+made.ID, fmt.Sprint(startCut, "_PID=", box))
				hub.Stderr = os.Stderr
				out, err := hub.StdoutPipe()
				check(t, err)
				check(t, hub.Start())
				line, err := bufio.NewReader(out).ReadString('\n')
				check(t, err)
				check(t, hub.Process.Kill())
				if hub.Wait(); line != "saved\n" || hub.ProcessState.Exited() {
					t.Fatal("the hub didn't get to the cut", line)
				}
			}
			check(t, syscall.Kill(box, syscall.SIGCONT))
			f.hub(t)

			var saved StartedAgent
			check(t, f.db.DB.QueryRow("SELECT agent,job FROM box_starts WHERE request_key='two'").Scan(&saved.Agent, &saved.Run))
			if told != nil && *told != saved {
				t.Fatal("answered", *told, "and saved", saved)
			}
			repeat := func() {
				t.Helper()
				got, err := f.m.StartAgent(t.Context(), f.s, cutAsk(made.ID, "two"))
				if err != nil || got != saved || count(t, f.db, "box_starts") != 2 || count(t, f.db, "box_drivers") != 2 {
					t.Fatal(got, err, saved, count(t, f.db, "box_drivers"))
				}
			}
			repeat() // the box may not have been reached yet
			f.opened(t, made.ID)
			// Whether or not the box got the start, the hub finds out.
			until(t, "the start to be settled", func() bool {
				var n int
				check(t, f.db.DB.QueryRow("SELECT count(*) FROM box_starts WHERE outcome IN ('pending','unknown')").Scan(&n))
				return n == 0
			})
			repeat()
			if n := count(t, f.db, "box_processes"); n > 2 {
				t.Fatal(n, "processes for two agents")
			}
		})
	}
}

func cutAsk(box, key string) AgentStart {
	return AgentStart{Device: "dev_phone", Key: key, Box: box, Harness: "claude"}
}

func count(t *testing.T, db *store.Store, table string) (n int) {
	t.Helper()
	check(t, db.DB.QueryRow("SELECT count(*) FROM "+table).Scan(&n))
	return n
}

// startingHub starts two agents, the second with its box frozen, says when
// that one is saved and waits to be killed.
func startingHub(t *testing.T) {
	root, id := os.Getenv(startCut+"_ROOT"), os.Getenv(startCut+"_BOX")
	s := Setup{Home: root, RuntimeDir: root, ConfigHome: root, DataHome: root}
	check(t, json.Unmarshal([]byte(os.Getenv(startCut+"_SET")), &s.Settings))
	s.Republish = func(id string, want launch.Settings, _ SaveFolder) error { return publish(root, id, want) }
	s.Unit = func(context.Context, string, string) (string, error) { return "run " + os.Getenv(startCut+"_PID"), nil }
	db, err := store.Open(os.Getenv(startCut + "_DIR"))
	check(t, err)
	m := lockRoot(t, root)
	check(t, m.Attach(db))
	check(t, m.Supervise(t.Context(), s))
	until(t, "the box to open", func() bool { return m.open(id) })
	_, err = m.StartAgent(t.Context(), s, cutAsk(id, "one"))
	check(t, err)
	var box int
	_, err = fmt.Sscan(os.Getenv(startCut+"_PID"), &box)
	check(t, err)
	check(t, syscall.Kill(box, syscall.SIGSTOP))
	go m.StartAgent(context.Background(), s, cutAsk(id, "two"))
	until(t, "the start to be saved", func() bool { return count(t, db, "box_starts") == 2 })
	fmt.Println("saved")
	select {}
}
