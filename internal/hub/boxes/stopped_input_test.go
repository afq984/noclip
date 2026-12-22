package boxes

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/testherdr"
)

// The first agent takes one line and closes its input but keeps running.
// It talks again, and exits, when a file tells it to. The second one
// copies its input to a file.
const (
	deafAgent = `read -r line; printf '%s\n' "$line" >"$1/deaf"; exec <&-
		printf '%s\n' "$2"; : >"$1/shut"
		while [ ! -e "$1/talk" ]; do sleep .02; done; printf '%s\n' "$2"; : >"$1/said"
		while [ ! -e "$1/quit" ]; do sleep .02; done`
	goodAgent = `exec cat >"$1/good"`
)

func waitFile(t *testing.T, path string, want []byte) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		got, err := os.ReadFile(path)
		if err == nil && bytes.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s has %q (%v), want %q", filepath.Base(path), got, err, want)
		}
	}
}

// Run the box program itself, since only it decides that an input stopped.
func realBox(t *testing.T) (*outputPeer, string) {
	t.Helper()
	m, f := manager(t)
	b := f.stopped(t)
	f.exec(t, "UPDATE boxes SET runtime_dir=? WHERE id=?", m.runtime, b.ID)
	check(t, f.starting(t.Context(), f.want(t, b.ID, "stopped", 1, 0, "")))
	b = f.want(t, b.ID, "starting", 1, 1, "")
	fd, err := launch.Listen(m.runtime, b.ID)
	check(t, err)
	l := os.NewFile(uintptr(fd), "box.sock")
	defer l.Close()
	cmd := exec.Command(testherdr.RequireBinary(t, "NOCLIP_BOX_BIN"), "--state", t.TempDir())
	cmd.Env, cmd.Stderr, cmd.ExtraFiles = []string{"PATH=/usr/bin:/bin"}, os.Stderr, []*os.File{l}
	check(t, cmd.Start())
	path := launch.SocketPath(m.runtime, b.ID)
	t.Cleanup(func() {
		// Outside its namespace the box can't end the agents. Both end by
		// themselves, on the files below and on the end of input.
		cmd.Process.Kill()
		cmd.Wait()
	})
	box := client.New(path, "")
	defer box.Close()
	_, err = box.Watch(t.Context(), 0, 0)
	check(t, err)
	check(t, f.running(t.Context(), b, box.Instance(), wire.Version))
	b = f.want(t, b.ID, "running", 1, 1, box.Instance())
	dir := t.TempDir()
	t.Cleanup(func() {
		for _, name := range []string{"talk", "quit"} {
			os.WriteFile(filepath.Join(dir, name), nil, 0600)
		}
	})
	for i, script := range []string{deafAgent, goodAgent} {
		args := []string{"/bin/sh", "-c", script, "agent", dir, streamMore[:len(streamMore)-1]}
		n, err := box.Start(t.Context(), uint64(i+1), client.Command{Args: args}, func(client.Pending) error { return nil })
		check(t, err)
		if n != i+1 {
			t.Fatalf("process %d", n)
		}
	}
	return &outputPeer{fixture: f, m: m, r: getRouter(t, m, b), b: b, k: f.claude(t, b, firstLine, 1)}, dir
}

// One agent stopped reading its input before the hub went away. The other
// agents get the box back, and the stopped one can be read, ended and
// released. No prompt arrives twice.
func TestAdmissionStoppedInput(t *testing.T) {
	p, dir := realBox(t)
	ctx, k := t.Context(), p.k
	good := p.claude(t, p.b, secondLine, 2)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	// These agents never report on a prompt, so don't wait for that.
	now := func(claude.Queue) (bool, error) { return true, nil }
	send := func(k child, key string) (input, input) {
		t.Helper()
		hold, err := p.r.holdPrompt(ctx, k, message(key), blocks())
		check(t, err)
		got, err := p.r.dispatchPrompt(ctx, hold, now)
		if got.Outcome == "" {
			t.Fatalf("no outcome for %s: %v", key, err)
		}
		return hold, got
	}
	open := func() {
		t.Helper()
		x := receive(t, openOne(ctx, p.m, p.records))
		check(t, x.err)
	}
	admit(p.r)
	first, got := send(k, "first")
	if got.Outcome != client.Written {
		t.Fatalf("first prompt %+v", got)
	}
	waitFile(t, filepath.Join(dir, "shut"), nil)
	if _, got := send(k, "second"); got.Outcome != client.NotWritten {
		t.Fatalf("second prompt %+v", got)
	}
	left, err := p.r.holdPrompt(ctx, k, message("left"), blocks())
	check(t, err)
	p.status(t, k, "ready/open")

	p.restart(t)
	open()
	p.status(t, k, "ready/closed")
	p.status(t, good, "ready/open")
	if at := p.point(t, k).Stdout; at != int64(len(streamMore)) {
		t.Fatalf("read %d bytes of the stopped agent", at)
	}
	refusedPrompt(t, p.r, k)
	_, err = p.r.dispatchPrompt(ctx, left, now)
	refused(t, "a write to stopped input", err)
	old, err := p.oldHolds(ctx, p.b.ID)
	check(t, err)
	if !reflect.DeepEqual(old, []input{left}) {
		t.Fatalf("old holds %+v", old)
	}
	next, got := send(good, "next")
	if got.Outcome != client.Written {
		t.Fatalf("neighbour's prompt %+v", got)
	}
	want := bytes.Clone(next.Body)
	waitFile(t, filepath.Join(dir, "good"), want)

	// Later output still arrives, over another restart.
	check(t, os.WriteFile(filepath.Join(dir, "talk"), nil, 0600))
	waitFile(t, filepath.Join(dir, "said"), nil)
	p.restart(t)
	open()
	if at := p.point(t, k).Stdout; at != 2*int64(len(streamMore)) {
		t.Fatalf("read %d bytes of the stopped agent", at)
	}
	next, got = send(good, "again")
	if got.Outcome != client.Written {
		t.Fatalf("neighbour's second prompt %+v", got)
	}
	want = append(want, next.Body...)

	// It's stopping already, so another Stop has nothing to do. A signal ends it.
	_, err = p.r.stopInput(ctx, k, endRequest("stop"))
	refused(t, "a Stop after the close", err)
	check(t, p.r.client.Signal(ctx, k.Process, syscall.SIGKILL, true))
	for deadline := time.Now().Add(5 * time.Second); ; {
		w, err := p.r.watch(ctx, 0, 0)
		check(t, err)
		if w.Processes[0].Exit != nil && w.Processes[0].Stdout.EOF && w.Processes[0].Stderr.EOF {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent didn't exit")
		}
	}
	open()
	var state string
	check(t, p.db.DB.QueryRow(`SELECT d.disposition||'/'||p.exit_code||'/'||p.forget_state FROM box_drivers d
		JOIN box_starts s USING(box,job) JOIN box_processes p USING(box,instance,process) WHERE process=1`).Scan(&state))
	if state != "ended/-9/forgotten" {
		t.Fatalf("stopped agent is %s", state)
	}
	next, got = send(good, "last")
	if got.Outcome != client.Written {
		t.Fatalf("neighbour's last prompt %+v", got)
	}
	waitFile(t, filepath.Join(dir, "good"), append(want, next.Body...))
	waitFile(t, filepath.Join(dir, "deaf"), first.Body)
}

func TestSuspendedHold(t *testing.T) {
	p := readyPeer(t)
	h := p.hold(t, p.k, "held", firstLine)
	list := func(runnable, old []input) {
		t.Helper()
		heads, err := p.holdHeads(t.Context(), p.b)
		check(t, err)
		past, err := p.oldHolds(t.Context(), p.b.ID)
		check(t, err)
		if !reflect.DeepEqual(heads, runnable) || !reflect.DeepEqual(past, old) {
			t.Fatalf("runnable %+v, old %+v", heads, past)
		}
	}
	list([]input{h}, nil)
	p.feed(t, "stray\n")
	list(nil, []input{h})
}

// A reason names the agent and the check, whatever the box answered.
func TestAdmissionReason(t *testing.T) {
	p := readyPeer(t)
	p.exec(t, "UPDATE box_processes SET input_state='closing'")
	frames := recoveryFrames(t, p.l, p.b)
	x := serveOpen(t, frames, openOne(t.Context(), p.m, p.records), func(q recoveryFrame) wire.Reply {
		if q.Op == "close" {
			return wire.Reply{Error: "raw text"}
		}
		return idleBox(t, wire.Process{Number: 1})(q)
	})
	wantReason(t, x.err, firstLine, "its input isn't closed")
	barred(t, p.r)
}

// A named reason must not hide a replaced box from retirement.
func TestAdmissionNamedReplacement(t *testing.T) {
	p := readyPeer(t)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	found := refuse(p.k, "check", &client.InstanceError{Want: p.b.Instance, Got: "next"})
	_, _, err := p.records.reopen(ctx, p.m, p.b, outputPass{}, found)
	refused(t, "a box that never answers", err)
	b, err := p.load(t.Context(), p.b.ID)
	check(t, err)
	if b.Phase != "starting" || b.Instance != "" || b.retired != 1 {
		t.Fatalf("box %+v", b)
	}
}
