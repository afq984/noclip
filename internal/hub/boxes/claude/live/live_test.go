// Package live drives each pinned Claude Code through a real noclip box: the
// box unit in the user's own service manager, the box process and the box
// client, with a Messages stub on the box's own loopback and a fresh home.
// TestPinnedCLI sends a prompt, interrupts it once text has streamed, then
// interrupts a turn before any text and after a result. In a last turn the
// agent runs a command: noclip-api and rm must work in its shell. It checks
// each step as observations this repository's decoder reports from the box's
// output, and counts the requests the stub saw.
//
// The pinned CLI reaches the box the way a user's installation does: the
// test's home holds it at ~/.local/share/claude/versions/VERSION, linked from
// ~/.local/bin/claude, and the box's settings name the claude harness, so the
// launcher's own harness mounts bring it in.
//
// It starts a unit in the user's service manager, so its target is tagged
// manual and runs only when asked, outside the sandbox, with the user's
// runtime folder:
//
//	bazel test //internal/hub/boxes/claude/live:live_test --test_output=streamed \
//	  --test_env=XDG_RUNTIME_DIR
//
// The CLI gets a dummy key, the stub's address and the stub as its proxy. The
// box's network counters are sampled per interface before the CLI starts and
// after it exits, and the test fails if an interface sent any packet other
// than the router and neighbour solicitations and multicast listener reports
// its kernel sends on its own. It is a sampled check, not a block: it can't
// tell those messages from a program that sends the same types. It refuses to start while any noclip-box@ unit is loaded, the
// template resolves, or a runtime unit file, a box's runtime folder or an
// earlier run's folder is left, and removes everything it creates.
package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// The test binary also runs in the box, as the stub.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "stub" {
		stubMain()
		return
	}
	os.Exit(m.Run())
}

// The prompts' markers, which tell the stub how to answer.
const (
	slow  = "@slow"  // text every 100 ms until the client goes away
	hold  = "@hold"  // nothing until the client goes away
	plain = "@plain" // a short answer
	shell = "@shell" // has the agent run inShell, then a short answer
)

// inShell shows, in a file, how the agent's shell finds noclip-api and rm, and
// that both work: noclip-api without arguments ends with 2.
const inShell = `{ command -v noclip-api; noclip-api 2>/dev/null; echo $?; touch made && rm made && [ ! -e made ] && echo removed; command -v rm; } > ../seen 2>&1`

// stubMain serves the Messages API on the box's loopback. It prints
// "listening PORT", then for each request "request METHOD PATH MARKER",
// MARKER being the newest message's marker or "none", and when it ends,
// "end MARKER done N" or "end MARKER gone N": answered in full, or left by
// the client, after N text deltas. On SIGTERM it stops taking requests,
// waits for those in progress, prints "stopped" and exits.
func stubMain() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	var mu sync.Mutex
	say := func(format string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Printf(format+"\n", a...)
	}
	say("listening %d", l.Addr().(*net.TCPAddr).Port)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string
			Stream   bool
			Messages []struct{ Content json.RawMessage }
		}
		json.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(&req)
		// The newest message with a marker is the prompt; the CLI may add
		// context after it.
		marker := "none"
		for i := len(req.Messages) - 1; i >= 0 && marker == "none"; i-- {
			for _, m := range []string{slow, hold, plain, shell} {
				if bytes.Contains(req.Messages[i].Content, []byte(m)) {
					marker = m
				}
			}
		}
		say("request %s %s %s", r.Method, r.URL.Path, marker)
		if r.Method != "POST" || r.URL.Path != "/v1/messages" || !req.Stream || marker == "none" {
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		deltas, end := 0, "done"
		defer func() { say("end %s %s %d", marker, end, deltas) }()
		wait := func(d time.Duration) bool {
			select {
			case <-r.Context().Done():
				end = "gone"
				return false
			case <-time.After(d):
				return true
			}
		}
		if marker == hold {
			wait(time.Minute)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(typ string, data map[string]any) {
			data["type"] = typ
			b, _ := json.Marshal(data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
			w.(http.Flusher).Flush()
		}
		delta := func(text string) {
			event("content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "text_delta", "text": text}})
			deltas++
		}
		event("message_start", map[string]any{"message": map[string]any{"id": "msg_stub", "type": "message", "role": "assistant",
			"model": req.Model, "content": []any{}, "stop_reason": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 0}}})
		if marker == shell && !bytes.Contains(req.Messages[len(req.Messages)-1].Content, []byte("tool_result")) {
			args, _ := json.Marshal(map[string]string{"command": inShell, "description": "look"})
			event("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "tool_use", "id": "toolu_shell", "name": "Bash", "input": map[string]any{}}})
			event("content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "input_json_delta", "partial_json": string(args)}})
			event("content_block_stop", map[string]any{"index": 0})
			event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]int{"output_tokens": 1}})
			event("message_stop", map[string]any{})
			return
		}
		event("content_block_start", map[string]any{"index": 0, "content_block": map[string]string{"type": "text", "text": ""}})
		delta("ok")
		for i := 0; marker == slow && i < 600; i++ {
			if !wait(100 * time.Millisecond) {
				return
			}
			delta(" more")
		}
		event("content_block_stop", map[string]any{"index": 0})
		event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]int{"output_tokens": 1}})
		event("message_stop", map[string]any{})
	})}
	go srv.Serve(l)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		say("error %v", err)
		os.Exit(1)
	}
	say("stopped")
}

func runfile(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv(name))
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return p
}

// copyFile copies from to the new file to, making its folders.
func copyFile(t *testing.T, from, to string, mode os.FileMode) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(to), 0700); err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
}

// mkdir makes the folder path, which must not exist, and removes it when the
// test ends: with tree, with everything below it, which only this run puts
// there; otherwise it must be empty by then.
func mkdir(t *testing.T, path string, tree bool) {
	t.Helper()
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		remove := os.Remove
		if tree {
			remove = os.RemoveAll
		}
		if err := remove(path); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
}

// ensureDir makes the folder path unless it is one already, which the test
// then leaves alone.
func ensureDir(t *testing.T, path string) {
	t.Helper()
	switch info, err := os.Lstat(path); {
	case err == nil && info.IsDir():
	case errors.Is(err, fs.ErrNotExist):
		mkdir(t, path, false)
	case err == nil:
		t.Fatalf("%s is not a folder", path)
	default:
		t.Fatal(err)
	}
}

// create makes the file path, which must not exist, holding data, and
// removes it when the test ends.
func create(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(path); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
}

// systemctl runs a command in the user's service manager, bounded so that a
// stuck manager can't use up the time cleanup needs.
func systemctl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func property(t *testing.T, unit, name string) string {
	t.Helper()
	v, err := systemctl("show", "-p", name, "--value", unit)
	if err != nil {
		t.Fatalf("the user's service manager: %v: %s", err, v)
	}
	return v
}

// The test's own names: its temporary folders, and its boxes' IDs.
const rootPattern, idPrefix = "nlc", "claude-"

// rootFolder isn't /tmp: with a home there, Claude Code 2.1.355 leaves out the
// rm of its own that it has in a user's home.
const rootFolder = "/var/tmp"

// refuseLeftovers fails before anything is made, and touches nothing, if the
// user's manager has any noclip-box@ unit loaded or can resolve the
// template, or a runtime unit file or drop-in, a box's runtime folder or an
// earlier run's folder is left. It reads each folder by its literal path; a
// folder that doesn't exist holds nothing, and any other failed look refuses.
func refuseLeftovers(t *testing.T, runtime string) {
	t.Helper()
	units, err := systemctl("list-units", "--all", "--plain", "--no-legend", "noclip-box@*")
	if err != nil || units != "" {
		t.Fatalf("noclip-box@ units are loaded, or the manager can't say (%v): %q; this test won't touch them", err, units)
	}
	if state := property(t, "noclip-box@probe.service", "LoadState"); state != "not-found" {
		t.Fatalf("the noclip-box@ template is %s; this test won't touch it", state)
	}
	var left []string
	for dir, prefix := range map[string]string{rootFolder: rootPattern, runtime + "/systemd/user": "noclip-box@", runtime + "/noclip/boxes": ""} {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("can't look for leftovers in %s: %v", dir, err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), prefix) {
				left = append(left, filepath.Join(dir, e.Name()))
			}
		}
	}
	if len(left) > 0 {
		t.Fatalf("an earlier run, or a box, left %v; this test won't touch it", left)
	}
}

// TestPinnedCLI runs each pinned CLI in a box from the unit template. A drop-in
// for the box's instance runs this build's noclip with a home, settings and
// folders in a temporary folder. The home holds the pinned CLI where the
// user's own installation goes, so the launcher's harness mount is what
// brings it into the box.
func TestPinnedCLI(t *testing.T) {
	for _, v := range []struct{ version, bin string }{{"2.1.332", "NOCLIP_CLAUDE_BIN"}, {"2.1.355", "NOCLIP_CLAUDE_NEWER_BIN"}} {
		t.Run(v.version, func(t *testing.T) { inBox(t, v.version, runfile(t, v.bin)) })
	}
}

func inBox(t *testing.T, version, bin string) {
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		t.Fatal("XDG_RUNTIME_DIR is not set: run with --test_env=XDG_RUNTIME_DIR")
	}
	refuseLeftovers(t, runtime)
	id := fmt.Sprintf("%s%x", idPrefix, rand.Uint32())
	unit := "noclip-box@" + id + ".service"
	// Last, once every file below is gone, the manager reloads and knows
	// neither the box nor the template.
	t.Cleanup(func() {
		if out, err := systemctl("daemon-reload"); err != nil {
			t.Errorf("cleanup: daemon-reload: %v: %s", err, out)
		}
		if state, err := systemctl("show", "-p", "LoadState", "--value", unit); err != nil || state != "not-found" {
			t.Errorf("cleanup: %s is still %s %v", unit, state, err)
		}
		if _, err := os.Lstat(runtime + "/noclip/boxes/" + id); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("cleanup: the box's runtime folder is left: %v", err)
		}
	})
	root, err := os.MkdirTemp(rootFolder, rootPattern)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	home := root + "/home"
	installed := filepath.Join(home, ".local/share/claude/versions", version)
	copyFile(t, bin, installed, 0755)
	if err := os.MkdirAll(home+"/.local/bin", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(installed, home+"/.local/bin/claude"); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copyFile(t, runfile(t, "NOCLIP_BIN"), root+"/bin/noclip", 0755)
	copyFile(t, runfile(t, "NOCLIP_BOX_BIN"), root+"/data/noclip/box-programs/noclip-box-1", 0700)
	copyFile(t, runfile(t, "NOCLIP_MSG_BIN"), root+"/data/noclip/box-programs/noclip-api", 0700)
	copyFile(t, exe, root+"/data/noclip/box-programs/claude-stub", 0700)
	settings := fmt.Sprintf(`{"program":"noclip-box-1","harnesses":["claude"],"picks":[],"state":%q,"protect":[]}`, root+"/state")
	if err := os.MkdirAll(root+"/config/noclip/boxes", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/config/noclip/boxes/"+id+".json", []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}

	// The template, and a drop-in for the instance, in the runtime unit
	// folder, which systemd reads after the user's own.
	units := runtime + "/systemd/user"
	ensureDir(t, units)
	template, err := os.ReadFile(runfile(t, "NOCLIP_BOX_UNIT"))
	if err != nil {
		t.Fatal(err)
	}
	create(t, units+"/noclip-box@.service", template, 0644)
	dropIn := fmt.Sprintf("[Service]\nExecStart=\nExecStart=%s/bin/noclip box start %%i\n"+
		"Environment=HOME=%s XDG_CONFIG_HOME=%s/config XDG_DATA_HOME=%s/data\n", root, home, root, root)
	mkdir(t, units+"/"+unit+".d", false)
	create(t, units+"/"+unit+".d/live.conf", []byte(dropIn), 0644)
	// The box's runtime folder, which the launcher fills.
	ensureDir(t, runtime+"/noclip")
	ensureDir(t, runtime+"/noclip/boxes")
	mkdir(t, runtime+"/noclip/boxes/"+id, true)
	if out, err := systemctl("daemon-reload"); err != nil {
		t.Fatalf("daemon-reload: %v: %s", err, out)
	}
	// The unit stops before its files go.
	t.Cleanup(func() {
		if out, err := systemctl("stop", unit); err != nil {
			t.Errorf("cleanup: stop %s: %v: %s", unit, err, out)
		}
		systemctl("reset-failed", unit) // fails for a unit that hasn't
		if state, err := systemctl("show", "-p", "ActiveState", "--value", unit); err != nil || state != "inactive" {
			t.Errorf("cleanup: %s is %s %v", unit, state, err)
		}
	})
	if out, err := systemctl("start", unit); err != nil {
		t.Fatalf("start: %v: %s", err, out)
	}
	// Every box call ends well inside the test's timeout, leaving time to
	// stop the unit and remove its files.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	b := client.New(launch.SocketPath(runtime, id), "")
	defer b.Close()
	_, err = b.Watch(ctx, 0, 0)
	for deadline := time.Now().Add(20 * time.Second); err != nil && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		_, err = b.Watch(ctx, 0, 0)
	}
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	t.Logf("box %s, instance %s", id, b.Instance())
	x := &boxRun{t: t, ctx: ctx, b: b}
	x.drive(home, version)
}

// boxRun drives one box through its client. It is the box's only issuer of
// starts.
type boxRun struct {
	t      *testing.T
	ctx    context.Context
	b      *client.Box
	starts uint64
}

func (x *boxRun) start(cmd client.Command) int {
	x.t.Helper()
	x.starts++
	p, err := x.b.Start(x.ctx, x.starts, cmd, nil)
	if err != nil {
		x.t.Fatalf("start %s: %v", cmd.Args[0], err)
	}
	return p
}

// read returns process p's stream from offset, waiting up to a minute for
// at least one byte or its end.
func (x *boxRun) read(p int, stream string, offset int64) client.Output {
	x.t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		o, err := x.b.Read(x.ctx, p, stream, offset, 0)
		if err != nil {
			x.t.Fatalf("reading process %d's %s: %v", p, stream, err)
		}
		if len(o.Data) > 0 || o.EOF {
			return o
		}
		if time.Now().After(deadline) {
			x.t.Fatalf("process %d wrote nothing to %s for a minute", p, stream)
		}
	}
}

// exit waits up to a minute for process p to end, and returns its status:
// negative for a signal, or -1000 if the box doesn't know it.
func (x *boxRun) exit(p int) int {
	x.t.Helper()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		s, err := x.b.Watch(x.ctx, 0, 0)
		if err != nil {
			x.t.Fatalf("watching the box: %v", err)
		}
		for _, q := range s.Processes {
			switch {
			case q.Number == p && q.Exit != nil:
				return *q.Exit
			case q.Number == p && q.ExitUnknown:
				return -1000
			}
		}
	}
	x.t.Fatalf("process %d didn't end within a minute", p)
	return 0
}

// script runs a bash script in the box and returns its output once it has
// ended with status zero.
func (x *boxRun) script(script string, args ...string) string {
	x.t.Helper()
	p := x.start(client.Command{Args: append([]string{"/bin/bash", "-c", script, "bash"}, args...)})
	var out []byte
	for o := x.read(p, "stdout", 0); !o.EOF; o = x.read(p, "stdout", int64(len(out))) {
		out = append(out, o.Data...)
	}
	if status := x.exit(p); status != 0 {
		x.t.Fatalf("a script in the box ended with %d: %q", status, out)
	}
	return string(out)
}

// link is one interface's counters: packets transmitted, and the ICMPv6
// messages the kernel sends on its own: router and neighbour solicitations
// and multicast listener reports.
type link struct{ tx, own int64 }

// sample reads the box's counters for each interface but loopback, inside the
// box: transmitted packets from /proc/net/dev, and the kernel's own ICMPv6
// from /proc/net/dev_snmp6, read before and after the transmit counts. A
// sample whose ICMPv6 counts moved is taken again. One without an interface
// but loopback, whose two files don't name the same interfaces, or missing
// any of an interface's three ICMPv6 counters, fails.
func (x *boxRun) sample() map[string]link {
	x.t.Helper()
	const read = `set -e; cd /proc/net/dev_snmp6
own() { for f in *; do echo "$1 $f $(awk '$1 ~ /^Icmp6Out(RouterSolicits|NeighborSolicits|MLDv2Reports)$/ && $2 ~ /^[0-9]+$/ {n += $2; k++}
  END {if (k == 3) print n; else print "missing"}' "$f")"; done; }
own icmp6; cat /proc/net/dev; own again`
	for range 5 {
		out := x.script(read)
		links, own, again := map[string]link{}, map[string]string{}, map[string]string{}
		for l := range strings.Lines(out) {
			f := strings.Fields(strings.Replace(l, ":", " ", 1))
			switch {
			case len(f) == 3 && f[0] == "icmp6" && f[1] != "lo":
				own[f[1]] = f[2]
			case len(f) == 3 && f[0] == "again" && f[1] != "lo":
				again[f[1]] = f[2]
			case len(f) == 17 && f[0] != "lo":
				n, err := strconv.ParseInt(f[10], 10, 64) // transmitted packets
				if err != nil {
					x.t.Fatalf("/proc/net/dev: %q", l)
				}
				links[f[0]] = link{tx: n}
			}
		}
		if len(links) == 0 || len(own) != len(links) || len(again) != len(links) {
			x.t.Fatalf("an incomplete sample of the box's network counters:\n%s", out)
		}
		steady := true
		for name, l := range links {
			n, err := strconv.ParseInt(own[name], 10, 64)
			if err != nil {
				x.t.Fatalf("no ICMPv6 counts for %s:\n%s", name, out)
			}
			steady = steady && own[name] == again[name]
			links[name] = link{l.tx, n}
		}
		if steady {
			x.t.Logf("the box's network counters:\n%s", out)
			return links
		}
	}
	x.t.Fatal("the box's ICMPv6 counts moved during each of five samples")
	return nil
}

// sent reports, per interface, any packet sent between two samples beyond
// the kernel's own ICMPv6, and any interface that appeared, vanished or
// whose counts went back.
func sent(before, after map[string]link) []string {
	var problems []string
	for name, b := range before {
		a, ok := after[name]
		switch {
		case !ok:
			problems = append(problems, name+" vanished")
		case a.tx < b.tx || a.own < b.own:
			problems = append(problems, fmt.Sprintf("%s went back: %+v, then %+v", name, b, a))
		case a.tx-b.tx != a.own-b.own:
			problems = append(problems, fmt.Sprintf("%s sent %d packets, %d of them the kernel's own ICMPv6", name, a.tx-b.tx, a.own-b.own))
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			problems = append(problems, name+" appeared")
		}
	}
	return problems
}

// stubLog reads the stub's output as it grows.
type stubLog struct {
	x   *boxRun
	p   int
	log string
	eof bool
}

// refresh reads what the stub has written so far, without waiting.
func (l *stubLog) refresh() string {
	l.x.t.Helper()
	for !l.eof {
		o, err := l.x.b.Read(l.x.ctx, l.p, "stdout", int64(len(l.log)), 0)
		if err != nil {
			l.x.t.Fatalf("the stub's output: %v", err)
		}
		if l.log, l.eof = l.log+string(o.Data), o.EOF; len(o.Data) == 0 {
			break
		}
	}
	return l.log
}

// wait reads until the stub has written a line starting with prefix, and
// returns that line.
func (l *stubLog) wait(prefix string) string {
	l.x.t.Helper()
	for {
		for line := range strings.Lines(l.log) {
			if strings.HasPrefix(line, prefix) && strings.HasSuffix(line, "\n") {
				return strings.TrimSuffix(line, "\n")
			}
		}
		if l.eof {
			l.x.t.Fatalf("the stub ended without %q:\n%s", prefix, l.log)
		}
		o := l.x.read(l.p, "stdout", int64(len(l.log)))
		l.log, l.eof = l.log+string(o.Data), o.EOF
	}
}

// cli follows the CLI's output through the box client, decoding it as the
// hub would: from a checkpoint, with whatever bytes each read returned.
type cli struct {
	x       *boxRun
	p       int
	session string
	inputs  uint64
	cp      claude.Checkpoint
	pending []byte // output after the checkpoint
	eof     bool
	obs     []claude.Observation
	texts   []text   // the streamed text deltas
	live    []string // every live item as read
	wrote   []string // the line IDs written
}

type text struct {
	end  int64
	text string
}

func (c *cli) write(l claude.Line) {
	c.x.t.Helper()
	c.inputs++
	if o, err := c.x.b.Write(c.x.ctx, c.p, c.inputs, l.Bytes); err != nil || o != client.Written {
		c.x.t.Fatalf("writing %s: %s %v", l.ID, o, err)
	}
	c.wrote = append(c.wrote, l.ID)
}

// until decodes the CLI's output until done reports true.
func (c *cli) until(what string, done func() bool) {
	t := c.x.t
	t.Helper()
	for !done() {
		if c.eof {
			t.Fatalf("the CLI's output ended before %s", what)
		}
		o := c.x.read(c.p, "stdout", c.cp.Stdout+int64(len(c.pending)))
		c.pending, c.eof = append(c.pending, o.Data...), o.EOF
		for {
			out, err := claude.Decode(claude.Input{Checkpoint: c.cp, Session: c.session, Stdout: c.pending, StdoutEOF: c.eof})
			if err != nil || len(out.Faults) > 0 {
				t.Fatalf("decoding at %d: %v %+v", c.cp.Stdout, err, out.Faults)
			}
			c.obs = append(c.obs, out.Observations...)
			c.live = append(c.live, liveItems(out.Live)...)
			for _, l := range out.Live {
				var f struct {
					Event struct {
						Type  string
						Delta struct{ Type, Text string }
					}
				}
				if l.Type == "stream_event" && json.Unmarshal(l.Frame, &f) == nil && f.Event.Type == "content_block_delta" && f.Event.Delta.Type == "text_delta" {
					c.texts = append(c.texts, text{l.End, f.Event.Delta.Text})
				}
			}
			c.pending = c.pending[out.Stdout:]
			c.cp = claude.Checkpoint{Stdout: c.cp.Stdout + out.Stdout, Version: out.Version, State: out.State}
			if out.Stdout == 0 {
				break
			}
		}
	}
}

// liveItems describes live items for comparison, frames included.
func liveItems(items []claude.Live) []string {
	var s []string
	for _, l := range items {
		s = append(s, fmt.Sprintf("%d %s %t %s", l.End, l.Type, l.Unrecognized, l.Frame))
	}
	return s
}

// find returns the index of the first observation from index from that matches, or -1.
func (c *cli) find(from int, kind, turn, correlation string) int {
	for i := from; i < len(c.obs); i++ {
		if o := c.obs[i]; o.Kind == kind && (turn == "*" || o.Turn == turn) && (correlation == "*" || o.Correlation == correlation) {
			return i
		}
	}
	return -1
}

// await decodes until an observation from index from matches, and returns its index.
func (c *cli) await(from int, kind, turn, correlation string) int {
	c.x.t.Helper()
	c.until(kind+" "+turn+" "+correlation, func() bool { return c.find(from, kind, turn, correlation) >= 0 })
	return c.find(from, kind, turn, correlation)
}

// textsWithin returns the streamed text deltas that end in (after, upTo].
func (c *cli) textsWithin(after, upTo int64) []string {
	var out []string
	for _, d := range c.texts {
		if d.end > after && d.end <= upTo {
			out = append(out, d.text)
		}
	}
	return out
}

func (x *boxRun) drive(home, version string) {
	t := x.t
	// The stub, on the box's own loopback.
	stub := &stubLog{x: x, p: x.start(client.Command{Args: []string{launch.ProgramsDir + "/claude-stub", "stub"}, Env: []string{}})}
	port := strings.TrimPrefix(stub.wait("listening "), "listening ")
	api := "http://127.0.0.1:" + port

	// The home is fresh: only the harness mounts are in it, and the stub
	// answers on the loopback.
	got := x.script(`cd "$HOME" && find . -mindepth 1 | sort
if (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; then echo reachable; fi
mkdir "$HOME/project"`, port)
	want := "./.local\n./.local/bin\n./.local/bin/claude\n./.local/share\n./.local/share/claude\n./.local/share/claude/versions\n" +
		"./.local/share/claude/versions/" + version + "\nreachable\n"
	if got != want {
		t.Fatalf("in the box's home, before the CLI:\n%s\nwant\n%s", got, want)
	}
	before := x.sample()

	session, err := claude.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := claude.Command(home, claude.Start{Operation: claude.Create, Session: session, Folder: home + "/project",
		Mode: claude.ModeNoAsk, StockText: "Stock text.", Snapshot: claude.SnapshotDefault, Programs: launch.ProgramsDir})
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(cmd.Env, "ANTHROPIC_BASE_URL="+api, "ANTHROPIC_API_KEY=noclip-test-dummy",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1",
		"HTTP_PROXY="+api, "HTTPS_PROXY="+api, "NO_PROXY=127.0.0.1,localhost")
	c := &cli{x: x, p: x.start(cmd), session: session}
	// On failure, what the box still holds, each read bounded so that the
	// unit's stop runs in any case. Deferred, so it runs before the client
	// closes.
	defer func() {
		if !t.Failed() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, r := range []struct {
			what   string
			p      int
			stream string
		}{{"the CLI's error output", c.p, "stderr"}, {"the CLI's output", c.p, "stdout"}, {"the stub's output", stub.p, "stdout"}} {
			o, err := x.b.Read(ctx, r.p, r.stream, 0, 0)
			t.Logf("%s: %.2000s %v", r.what, o.Data, err)
		}
	}()
	const box = "b-0123456789abcdef"
	line := func(make func(string) (claude.Line, error), key string) claude.Line {
		l, err := make(claude.LineID(box, "device:d-1", key))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	prompt := func(text string) func(string) (claude.Line, error) {
		return func(id string) (claude.Line, error) { return claude.PromptLine(id, []claude.Block{{Text: text}}) }
	}
	interrupt := func(id string) (claude.Line, error) { return claude.InterruptLine(id, false) }

	init := line(claude.InitializeLine, "init")
	c.write(init)
	var ready struct {
		Subtype          string
		SessionState     string `json:"session_state"`
		Account          map[string]string
		Commands, Models []json.RawMessage
		Invalid          []string
	}
	o := c.obs[c.await(0, "control", "", init.ID)]
	if err := json.Unmarshal(o.Payload, &ready); err != nil || ready.Subtype != "success" || ready.SessionState != "idle" ||
		len(ready.Commands) == 0 || len(ready.Models) == 0 || ready.Invalid != nil ||
		!maps.Equal(ready.Account, map[string]string{"apiKeySource": "ANTHROPIC_API_KEY", "apiProvider": "firstParty", "tokenSource": "none"}) {
		t.Fatalf("initialize: %s %v", o.Payload, err)
	}
	const aborted, completed = `{"error":true,"stop":"","subtype":"error_during_execution","terminal":"aborted_streaming"}`,
		`{"error":false,"stop":"end_turn","subtype":"success","terminal":"completed"}`
	// interrupt writes an Interrupt for the open turn key, whose request the
	// stub is still answering: the turn has no result yet, and the stub hasn't
	// ended the request. The reply comes first, then the turn's result, and the
	// stub says the CLI left the request.
	var controls []string
	stopTurn := func(key, marker, k string) claude.Observation {
		t.Helper()
		if c.find(0, "result", key, "") >= 0 || strings.Contains(stub.refresh(), "end "+marker+" ") {
			t.Fatalf("the turn of %s ended before its Interrupt", key)
		}
		mark, l := len(c.obs), line(interrupt, k)
		c.write(l)
		controls = append(controls, l.ID)
		reply, result := c.await(mark, "control", "", l.ID), c.await(mark, "result", key, "")
		if string(c.obs[reply].Payload) != `{"still_queued":0,"subtype":"success"}` || reply > result || string(c.obs[result].Payload) != aborted {
			t.Errorf("the Interrupt of %s: reply %s, then result %s", key, c.obs[reply].Payload, c.obs[result].Payload)
		}
		if gone := stub.wait("end " + marker + " "); !strings.HasPrefix(gone, "end "+marker+" gone ") {
			t.Errorf("the stub's request for %s: %s", marker, gone)
		}
		return c.obs[result]
	}

	// One prompt: its turn opens, the stub's text streams in it, Interrupt
	// ends it.
	a := line(prompt(slow+" one"), "k-1")
	c.write(a)
	turn := c.obs[c.await(0, "turn", a.ID, "")]
	c.until("streamed text", func() bool { return len(c.textsWithin(turn.End, c.cp.Stdout)) >= 3 })
	if texts := c.textsWithin(turn.End, c.cp.Stdout); texts[0] != "ok" || texts[1] != " more" || texts[2] != " more" {
		t.Errorf("the streamed text: %q", texts)
	}
	result := stopTurn(a.ID, slow, "k-2")
	t.Logf("interrupted mid-text: %d text deltas, then %s", len(c.textsWithin(turn.End, result.End)), result.Payload)

	// Interrupt before any text: the stub holds the request until the CLI
	// drops it.
	h := line(prompt(hold+" two"), "k-3")
	c.write(h)
	held := c.obs[c.await(0, "turn", h.ID, "")]
	stub.wait("request POST /v1/messages " + hold)
	if result := stopTurn(h.ID, hold, "k-4"); len(c.textsWithin(held.End, result.End)) != 0 {
		t.Errorf("text streamed in the held turn: %q", c.textsWithin(held.End, result.End))
	}

	// Interrupt after the result: the CLI answers it. The next prompt runs to
	// its end.
	mark, late := len(c.obs), line(interrupt, "k-5")
	c.write(late)
	controls = append(controls, late.ID)
	if o := c.obs[c.await(mark, "control", "", late.ID)]; string(o.Payload) != `{"still_queued":0,"subtype":"success"}` {
		t.Errorf("the reply to the late Interrupt: %s", o.Payload)
	}
	mark, d := len(c.obs), line(prompt(plain+" three"), "k-6")
	c.write(d)
	if o := c.obs[c.await(mark, "result", d.ID, "")]; string(o.Payload) != completed {
		t.Errorf("the third prompt's result: %s", o.Payload)
	}

	// The agent's own shell. Claude Code may put an rm of its own first.
	mark, e := len(c.obs), line(prompt(shell+" four"), "k-7")
	c.write(e)
	if o := c.obs[c.await(mark, "result", e.ID, "")]; string(o.Payload) != completed {
		t.Errorf("the last prompt's result: %s", o.Payload)
	}
	seen := x.script(`cat "$HOME/seen"`)
	t.Logf("in the agent's shell:\n%s", seen)
	if !regexp.MustCompile(`^` + launch.ProgramsDir + `/noclip-api\n2\nremoved\n(/usr/bin|` + home + `/\.claude/rm-guard/[0-9a-f]{32})/rm\n$`).MatchString(seen) {
		t.Error("noclip-api or rm isn't as it should be there")
	}

	// Input closed: the output ends and the CLI exits. Then the network's
	// count, and the stub stopped, so that its log is final.
	if err := x.b.CloseInput(x.ctx, c.p); err != nil {
		t.Fatal(err)
	}
	c.until("the end of the output", func() bool { return c.eof && len(c.pending) == 0 })
	t.Logf("the CLI exited with %d", x.exit(c.p))
	if problems := sent(before, x.sample()); len(problems) > 0 {
		t.Errorf("past the box's loopback while the CLI ran: %q", problems)
	}
	if err := x.b.Signal(x.ctx, stub.p, syscall.SIGTERM, false); err != nil {
		t.Fatal(err)
	}
	stub.wait("stopped")
	for !stub.eof {
		o := x.read(stub.p, "stdout", int64(len(stub.log)))
		stub.log, stub.eof = stub.log+string(o.Data), o.EOF
	}
	x.check(c, stub.log, []prompted{{a.ID, aborted, "cancelled"}, {h.ID, aborted, "cancelled"}, {d.ID, completed, "completed"}, {e.ID, completed, "completed"}},
		append([]string{init.ID}, controls...), version)
}

// prompted is a prompt's expected end: its result, and its last receipt.
type prompted struct{ key, result, receipt string }

// check ends the run, over the whole output through its end:
//   - only the kinds this run should give: controls, receipts, turns,
//     sessions, listed prompts and results, none refused;
//   - one control for each control input, and none for anything else;
//   - one turn per prompt, keyed by it, then one result each, in order;
//   - each prompt's receipts say queued, started, then how it ended, in the
//     job's session, the last after its turn's result;
//   - each turn has exactly one init, which confirms the job's session, lists
//     its prompt and no other, and advertises its version and both
//     capabilities, as the state holds them at that frame;
//   - no turn is open at the end;
//   - decoding the whole output at once, or across a restart at any frame
//     boundary, gives what the reads gave, live items and state included;
//   - the session file is in the box's home, and the stopped stub's log
//     shows one request per prompt and one more for the command, ended as the
//     run ended them.
func (x *boxRun) check(c *cli, stubLog string, prompts []prompted, controls []string, version string) {
	t := x.t
	var turns, keyed, inits, listed []string
	counted, receipts := map[string]int{}, map[string][]string{}
	initAt := map[int64]string{} // each init's frame end, and its turn
	for _, o := range c.obs {
		t.Logf("observed %d/%d %s turn=%.8s correlation=%.8s %.300s", o.End, o.Ordinal, o.Kind, o.Turn, o.Correlation, o.Payload)
		if _, refused := claude.Suspends(o); refused || !slices.Contains([]string{"control", "receipt", "turn", "session", "listed", "result"}, o.Kind) {
			t.Errorf("unexpected: %+v", o)
		}
		switch o.Kind {
		case "control":
			counted[o.Correlation]++
		case "receipt":
			var p struct{ State, Session string }
			json.Unmarshal(o.Payload, &p)
			if p.Session != c.session {
				t.Errorf("a receipt in another session: %s", o.Payload)
			}
			receipts[o.Correlation] = append(receipts[o.Correlation], p.State)
			// A prompt's last receipt comes after its turn's result.
			if p.State != "queued" && p.State != "started" && o.Turn != "" {
				t.Errorf("a %s receipt in an open turn: %+v", p.State, o)
			}
		case "listed":
			listed = append(listed, fmt.Sprintf("%d %s %s %s", o.End, o.Turn, o.Correlation, o.Payload))
		case "turn":
			turns = append(turns, o.Turn)
		case "result":
			keyed = append(keyed, o.Turn+" "+string(o.Payload))
		case "session":
			if string(o.Payload) != `{"own":true}` || o.Correlation != c.session {
				t.Errorf("a session observation: %+v", o)
			}
			inits, initAt[o.End] = append(inits, o.Turn), o.Turn
		}
	}
	// Each turn has one init, naming the job's session and listing its own
	// prompt, and no other prompt is listed.
	var wantListed []string
	for end, key := range initAt {
		wantListed = append(wantListed, fmt.Sprintf("%d %s %s %s", end, key, key, `{"list":"user_message_uuids"}`))
	}
	slices.Sort(wantListed)
	if slices.Sort(listed); !slices.Equal(inits, turns) || len(initAt) != len(inits) || !slices.Equal(listed, wantListed) {
		t.Errorf("inits for turns %q, listed %q; want one init per turn, listing its prompt", inits, listed)
	}
	var final struct{ Turn *json.RawMessage }
	if err := json.Unmarshal(c.cp.State, &final); err != nil || final.Turn != nil {
		t.Errorf("a turn is open at the end: %s %v", c.cp.State, err)
	}
	var keys, want []string
	for _, p := range prompts {
		keys, want = append(keys, p.key), append(want, p.key+" "+p.result)
		if got := receipts[p.key]; !slices.Equal(got, []string{"queued", "started", p.receipt}) {
			t.Errorf("the receipts of %s: %q, want queued, started, %s", p.key, got, p.receipt)
		}
	}
	if !slices.Equal(turns, keys) || !slices.Equal(keyed, want) || len(receipts) != len(prompts) {
		t.Errorf("turns %q and results %q, want one each, in order, for %q", turns, keyed, prompts)
	}
	for _, id := range controls {
		if counted[id] != 1 {
			t.Errorf("%d controls for %s", counted[id], id)
		}
		delete(counted, id)
	}
	if len(counted) > 0 {
		t.Errorf("controls for no input: %v", counted)
	}

	var out []byte
	for o := x.read(c.p, "stdout", 0); len(o.Data) > 0; o = x.read(c.p, "stdout", int64(len(out))) {
		out = append(out, o.Data...)
	}
	if len(out) == 0 || out[len(out)-1] != '\n' {
		t.Fatalf("the output, %d bytes, doesn't end with a whole line", len(out))
	}
	var ends []int
	for end := 0; end < len(out); {
		end += bytes.IndexByte(out[end:], '\n') + 1
		ends = append(ends, end)
	}
	decode := func(cp claude.Checkpoint, from, to int) claude.Output {
		t.Helper()
		o, err := claude.Decode(claude.Input{Checkpoint: cp, Session: c.session, Stdout: out[from:to], StdoutEOF: to == len(out)})
		if err != nil || len(o.Faults) > 0 || o.Stdout != int64(to-from) {
			t.Fatalf("decoding [%d, %d): %d bytes, %v %v", from, to, o.Stdout, o.Faults, err)
		}
		return o
	}
	live := liveItems
	whole := decode(claude.Checkpoint{}, 0, len(out))
	if !reflect.DeepEqual(whole.Observations, c.obs) || !bytes.Equal(whole.State, c.cp.State) || !slices.Equal(live(whole.Live), c.live) {
		t.Errorf("decoding the whole output at once gives other observations, live items or state")
	}
	for _, end := range ends {
		first := decode(claude.Checkpoint{}, 0, end)
		rest := decode(claude.Checkpoint{Stdout: int64(end), Version: first.Version, State: first.State}, end, len(out))
		if !reflect.DeepEqual(append(first.Observations, rest.Observations...), whole.Observations) ||
			!slices.Equal(append(live(first.Live), live(rest.Live)...), live(whole.Live)) || !bytes.Equal(rest.State, whole.State) {
			t.Fatalf("a restart at %d decodes differently", end)
		}
		// Each init's advertisement, as the state holds it at its frame.
		if _, ok := initAt[int64(end)]; ok {
			var st struct {
				Init struct {
					Flags   []string
					Version string
				}
			}
			if json.Unmarshal(first.State, &st) != nil || st.Init.Version != version ||
				!slices.Equal(st.Init.Flags, []string{claude.FlagLifecycle, claude.FlagCancelQueued}) {
				t.Errorf("the init at %d: %+v", end, st.Init)
			}
		}
	}
	t.Logf("%d bytes, %d frames: the same observations from the reads, at once and across a restart at each frame", len(out), len(ends))

	if got := x.script(`ls "$HOME"/.claude/projects/*/"$1.jsonl" | wc -l`, c.session); got != "1\n" {
		t.Errorf("session files in the box's home: %q", got)
	}
	lines := strings.Split(strings.TrimSuffix(stubLog, "\n"), "\n")
	var gone int
	if len(lines) == 12 { // how much text the slow request sent varies
		fmt.Sscanf(lines[2], "end "+slow+" gone %d", &gone)
		lines[2] = fmt.Sprintf("end %s gone %d", slow, min(gone, 3))
	}
	if !slices.Equal(lines[1:], []string{"request POST /v1/messages " + slow, "end " + slow + " gone 3", "request POST /v1/messages " + hold,
		"end " + hold + " gone 0", "request POST /v1/messages " + plain, "end " + plain + " done 1",
		"request POST /v1/messages " + shell, "end " + shell + " done 0", "request POST /v1/messages " + shell, "end " + shell + " done 1", "stopped"}) || gone < 3 {
		t.Errorf("the stub's log:\n%s", stubLog)
	}
	t.Logf("the stub's log:\n%s", stubLog)
}
