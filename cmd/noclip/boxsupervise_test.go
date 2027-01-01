package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/testbin"
)

// starting makes a box whose hub ended while its unit was starting.
func (e *creationEnv) starting(t *testing.T, key string) string {
	t.Helper()
	e.q.Key = key
	id := e.done(t, "").ID
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := e.setup(t)
	s.Unit = func(_ context.Context, _, op string) (string, error) {
		if op == "start" {
			e.m.Bar()
			cancel()
		}
		return "", nil
	}
	if e.m.SetRunning(ctx, id, s, true) == nil {
		t.Fatal("started")
	}
	e.restart(t)
	e.row(t, id, "starting", 1)
	return id
}

// A hub that starts opens the box that runs, notes the one that has ended, and
// ends in time while a third never answers.
func TestServeSupervisesBoxes(t *testing.T) {
	e := createEnv(t)
	well, gone, deaf := e.starting(t, "well"), e.starting(t, "gone"), e.starting(t, "deaf")
	e.close()
	s := serveAt(t, e.root)
	s.unit(gone, "dead")
	asked := make(chan struct{}, 9)
	for _, id := range []string{well, deaf} {
		s.unit(id, "running")
		s.emptyBox(id, func() bool {
			if id == deaf {
				asked <- struct{}{}
			}
			return id != deaf
		})
	}
	s.up()
	want := []string{well + " running  ", gone + " stopped  start_failed", deaf + " starting  start_unconfirmed"}
	slices.Sort(want)
	for until := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		_, snapshot := s.app(t)
		var all []hub.Box
		createCheck(t, json.Unmarshal(snapshot["boxes"], &all))
		var got []string
		for _, b := range all {
			got = append(got, fmt.Sprintf("%s %s %s %s", b.Box, b.Phase, b.Router, b.Reason))
		}
		if slices.Sort(got); slices.Equal(got, want) {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("the app has %q, want %q\n%s", got, want, s.out)
		}
	}
	<-asked
	begun := time.Now()
	s.stop()
	if took := time.Since(begun); took > 5*time.Second {
		t.Errorf("shutdown took %v", took)
	}
	s.noUnitChanges()
}

const emptyBoxInstance = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"

// emptyBox listens as a box that has no process, and answers when asked says so.
func (s *serveEnv) emptyBox(id string, answers func() bool) {
	s.t.Helper()
	fd, err := launch.Listen(s.root+"/run", id)
	createCheck(s.t, err)
	file := os.NewFile(uintptr(fd), "box.sock")
	l, err := net.FileListener(file)
	createCheck(s.t, errors.Join(err, file.Close()))
	s.t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if !answers() {
				continue
			}
			go func() {
				defer c.Close()
				var hello wire.Hello
				err := errors.Join(wire.Write(c, wire.Hello{Version: wire.Version, Instance: emptyBoxInstance}), wire.Read(c, &hello))
				for err == nil {
					var q wire.Request
					if err = wire.Read(c, &q); err == nil {
						err = wire.Write(c, wire.Reply{Counter: 1})
					}
				}
			}()
		}
	}()
}

func recordedMessageHost(t *testing.T) *serveEnv {
	t.Helper()
	s := newServe(t)
	config, err := os.ReadFile(s.root + "/cfg/noclip/noclip.toml")
	createCheck(t, err)
	putTestFile(t, s.root+"/cfg/noclip/noclip.toml", string(config)+"host_agents = true\n")
	putTestFile(t, s.root+"/home/units/noclip-host.service", "dead\n")
	s.up() // it records the host, and writes its settings before it asks for the start
	for until := time.Now().Add(20 * time.Second); !strings.Contains(s.calls(), "start noclip-host.service"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("the host isn't started: ", s.calls())
		}
	}
	s.stop()
	putTestFile(t, s.root+"/home/units/noclip-host.service", "running\n")
	createCheck(t, os.MkdirAll(s.root+"/state/boxes/host", 0700)) // the box's own work
	return s
}

// The hub that serves gives the host's agents their socket, knows its tokens and
// lists what the app shows. It gives a box none.
func TestServeMessages(t *testing.T) {
	s := recordedMessageHost(t)
	db, err := store.OpenWithBoxes(s.root + "/state")
	createCheck(t, err)
	for _, q := range []string{
		`UPDATE boxes SET phase='running',launch_revision=1 WHERE id='host'`,
		`INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at,last_start_id) VALUES('host','` + emptyBoxInstance + `',1,1,1,3)`,
		`INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,starter,outcome,
			session,operation,folder,mode,model,stock_version,snapshot_policy,accept_incomplete_scan)
			SELECT 'host','` + emptyBoxInstance + `',value,'j-'||value,'agent','device','k'||value,'a-'||value,'claude',1,iif(value=2,'a-1','owner'),'unknown',
			's-'||value,'create','/','auto','default',1,'default',0 FROM json_each('[1,2,3]')`,
		`INSERT INTO box_drivers(box,agent,job,harness,name,disposition) VALUES('host','a-1','j-1','claude','boss','unknown'),
			('host','a-2','j-2','claude','helper','unknown'),('host','a-3','j-3','claude','other','unknown')`,
	} {
		_, err := db.DB.Exec(q)
		createCheck(t, err)
	}
	createCheck(t, db.Close())
	s.emptyBox(launch.HostID, func() bool { return true })
	s.up()
	var secret struct{ HMACKey string }
	data, err := os.ReadFile(s.root + "/state/secrets.json")
	createCheck(t, errors.Join(err, json.Unmarshal(data, &secret)))
	key, err := base64.RawURLEncoding.DecodeString(secret.HMACKey)
	createCheck(t, err)
	cmd := exec.Command(testbin.RequireBinary(t, "NOCLIP_MSG_BIN"), "list")
	cmd.Env = []string{msgwire.SocketEnv + "=" + s.root + "/state/boxes/host/msg.sock", msgwire.TokenEnv + "=" + boxes.RunToken(key, "j-1")}
	out, err := cmd.CombinedOutput()
	if log := s.stop(); err != nil || string(out) != "a-2  helper  unknown\n" {
		t.Fatalf("%q %v\n%s", out, err, log)
	}
}

// The Host process and its agent survive a hub update. A replacement
// program must reach that agent through the PATH it already has, also under
// noclip-msg, the name an agent from before the update was told of.
func TestServeRefreshesMessages(t *testing.T) {
	s := recordedMessageHost(t)
	db, err := store.OpenWithBoxes(s.root + "/state")
	createCheck(t, err)
	_, err = db.DB.Exec("UPDATE boxes SET phase='starting',launch_revision=1 WHERE id='host'")
	createCheck(t, err)
	createCheck(t, db.Close())
	fd, err := launch.Listen(s.root+"/run", launch.HostID)
	createCheck(t, err)
	socket := os.NewFile(uintptr(fd), "box.sock")
	host := exec.Command(testbin.RequireBinary(t, "NOCLIP_BOX_BIN"), "--state", s.root+"/state/boxes/host")
	host.ExtraFiles = []*os.File{socket}
	host.Env = []string{"PATH=/usr/bin:/bin"}
	host.Stderr = os.Stderr
	createCheck(t, host.Start())
	socket.Close()
	defer func() { host.Process.Kill(); host.Wait() }()
	home := s.root + "/home"
	cli := home + "/.local/bin/claude"
	putTestFile(t, cli, `#!/bin/sh
read -r init || exit 1
id=${init#*\"request_id\":\"}; id=${id%%\"*}
printf '{"type":"control_response","response":{"request_id":"%s","subtype":"success"}}\n' "$id"
printf '%s\n' "$@" >"$HOME/args"
mv "$HOME/args" "$HOME/ready"
while [ ! -e "$HOME/go" ]; do sleep .02; done
printf '%s\n' '--- a' '+++ b' '@@ -1 +1 @@' '-old' '+new' | noclip-msg present --title Upgrade >"$HOME/result.tmp" 2>&1
mv "$HOME/result.tmp" "$HOME/result"
exec cat >/dev/null
`)
	createCheck(t, os.Chmod(cli, 0700))
	file := func(path string) string {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if data, e := os.ReadFile(path); e == nil {
				return string(data)
			}
			if time.Now().After(deadline) {
				t.Fatal("missing", path, s.stop())
			}
		}
	}
	socketPath := s.root + "/state/boxes/host/msg.sock"
	up := func() {
		s.up()
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if _, e := os.Stat(socketPath); e == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("no message socket", s.stop())
			}
		}
	}
	up()
	p := s.phone(t)
	p.send(t, map[string]any{"t": "agent.start", "box": "host", "harness": "claude", "key": "before"})
	p.until(t, func() bool { return p.last["ok"] != nil })
	if args := file(home + "/ready"); !strings.Contains(args, "noclip-api present --title") || strings.Contains(args, "noclip-msg") {
		t.Fatal("agent not told about present")
	}
	p.c.CloseNow()
	s.stop()
	// As the version before left it: one program, under the old name alone.
	msg := s.root + "/data/noclip/box-programs/noclip-msg"
	api := s.root + "/data/noclip/box-programs/noclip-api"
	createCheck(t, os.Remove(api))
	createCheck(t, installHubProgram(s.root+"/data", "noclip-msg", []byte("#!/bin/sh\necho unknown command\nexit 1\n")))
	createCheck(t, installHubProgram(s.root+"/data", "noclip-ops", []byte("another hub's")))
	up()
	putTestFile(t, home+"/go", "")
	result := file(home + "/result")
	log := s.stop()
	if !strings.Contains(result, "Presented change c1, revision 1") {
		t.Fatalf("%q\n%s", result, log)
	}
	for _, path := range []string{msg, api} {
		if !bytes.Equal([]byte(file(path)), embeddedMsg) {
			t.Fatal("wrong", path)
		}
	}
	if !bytes.Equal([]byte(file(s.root + "/data/noclip/box-programs/noclip-ops")), embeddedOps) {
		t.Fatal("wrong noclip-ops")
	}
}

func TestServeMsgFailure(t *testing.T) {
	s := newServe(t)
	config := s.root + "/cfg/noclip/noclip.toml"
	b, err := os.ReadFile(config)
	createCheck(t, err)
	putTestFile(t, config, string(b)+"host_agents = true\n")
	createCheck(t, os.MkdirAll(s.root+"/data/noclip/box-programs/noclip-api", 0700))
	s.up()
	if log := s.stop(); !strings.Contains(log, "could not refresh noclip-api") {
		t.Fatal(log)
	}
}
