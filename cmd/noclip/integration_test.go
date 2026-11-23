package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"debug/elf"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/admin"
	"github.com/afq984/noclip/internal/hub/auth"
	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/coder/websocket"
)

func TestEmbeddedArchitectures(t *testing.T) {
	files := embeddedCoordinators()
	if files == nil {
		t.Skip("plain Go uses --coord-dir")
	}
	for arch, machine := range map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64} {
		b, e := fs.ReadFile(files, "coordinators/coord-linux-"+arch)
		if e != nil {
			t.Fatal(e)
		}
		f, e := elf.NewFile(bytes.NewReader(b))
		if e != nil {
			t.Fatal(e)
		}
		if f.Machine != machine {
			t.Fatalf("%s embeds %s", arch, f.Machine)
		}
		for _, p := range f.Progs {
			if p.Type == elf.PT_INTERP || p.Type == elf.PT_DYNAMIC {
				t.Fatal("embedded coordinator is not static")
			}
		}
		f.Close()
	}
}

func nativeBinary(t *testing.T, env, path, pkg string) string {
	t.Helper()
	if b := testherdr.Binary(env); b != "" {
		return b
	}
	c := exec.Command("go", "build", "-buildvcs=false", "-o", path, pkg)
	c.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, e := c.CombinedOutput(); e != nil {
		t.Fatalf("build %s: %v %s", pkg, e, b)
	}
	return path
}
func write(t *testing.T, path string, b []byte, mode os.FileMode) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, b, mode); e != nil {
		t.Fatal(e)
	}
}
func inputBox(text string) string {
	return "answer\r\n──────────\r\n❯ " + text + "\r\n──────────\r\nfooter\r\n"
}
func paint(m *testherdr.Machine, text string) error {
	f, e := os.OpenFile(m.TTY, os.O_WRONLY, 0)
	if e != nil {
		return e
	}
	defer f.Close()
	_, e = io.WriteString(f, "\x1b[2J\x1b[H"+text)
	return e
}
func seedSession(t *testing.T, m *testherdr.Machine, id string) string {
	t.Helper()
	ps, e := m.Client.ProcessInfo(context.Background(), m.Pane)
	if e != nil || len(ps) == 0 {
		t.Fatal(ps, e)
	}
	pid := ps[0].PID
	stat, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if e != nil {
		t.Fatal(e)
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	start := fields[19]
	record := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":%s}`, pid, id, start)
	write(t, filepath.Join(m.Home, ".claude/sessions", strconv.Itoa(pid)+".json"), []byte(record), 0600)
	path := filepath.Join(m.Home, ".claude/projects/p", id+".jsonl")
	write(t, path, []byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"Synthetic Claude conversation"}]}}`+"\n"), 0600)
	return path
}
func appendPrompt(path, text string) (string, error) {
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if e != nil {
		return "", e
	}
	defer f.Close()
	off, e := f.Seek(0, io.SeekEnd)
	if e != nil {
		return "", e
	}
	row, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": text}})
	_, e = f.Write(append(row, '\n'))
	return fmt.Sprintf("%d:0", off), e
}

type renderResult struct {
	typed  time.Time
	prompt string
	err    error
}

// This fixture is a TUI, not a fake coordinator: observe real PTY bytes, render
// their echo, wait for real Enter, append the transcript and clear the input box.
func renderText(m *testherdr.Machine, path, text string, base int) <-chan renderResult {
	done := make(chan renderResult, 1)
	go func() {
		r := renderResult{}
		defer func() { done <- r }()
		deadline := time.Now().Add(12 * time.Second)
		echoed := false
		for time.Now().Before(deadline) {
			b, e := os.ReadFile(m.Input)
			if e != nil {
				r.err = e
				return
			}
			if len(b) >= base+len(text) && !echoed {
				if string(b[base:base+len(text)]) != text {
					r.err = fmt.Errorf("unexpected input %q", b[base:])
					return
				}
				r.typed = time.Now()
				if r.err = paint(m, inputBox(text)); r.err != nil {
					return
				}
				echoed = true
			}
			if echoed && len(b) > base+len(text) {
				if b[base+len(text)] != '\r' && b[base+len(text)] != '\n' {
					r.err = fmt.Errorf("expected Enter, got %q", b[base:])
					return
				}
				r.prompt, r.err = appendPrompt(path, text)
				if r.err == nil {
					r.err = paint(m, inputBox(""))
				}
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
		r.err = fmt.Errorf("TUI renderer timed out")
	}()
	return done
}

type phone struct {
	c        *websocket.Conn
	messages chan map[string]json.RawMessage
	errors   chan error
	agents   map[string]hub.Agent
	sends    map[string]map[string]json.RawMessage
	last     map[string]map[string]json.RawMessage
	id       int
}

func value[T any](m map[string]json.RawMessage, key string) T {
	var v T
	json.Unmarshal(m[key], &v)
	return v
}
func (p *phone) send(t *testing.T, m map[string]any) {
	t.Helper()
	p.id++
	if _, ok := m["id"]; !ok && m["t"] != "auth" {
		m["id"] = strconv.Itoa(p.id)
	}
	b, _ := json.Marshal(m)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if e := p.c.Write(ctx, websocket.MessageText, b); e != nil {
		t.Fatal(e)
	}
}
func (p *phone) until(t *testing.T, predicate func() bool) {
	t.Helper()
	timer := time.NewTimer(12 * time.Second)
	defer timer.Stop()
	for {
		if predicate() {
			return
		}
		select {
		case <-timer.C:
			t.Fatalf("phone timed out; agents=%+v sends=%v last=%v", p.agents, p.sends, p.last)
		case e := <-p.errors:
			t.Fatal(e)
		case m := <-p.messages:
			typ := value[string](m, "t")
			p.last[typ] = m
			switch typ {
			case "agents.snapshot", "agents.delta":
				field := "agents"
				if typ == "agents.delta" {
					field = "upsert"
					for _, item := range value[[]struct{ M, Term string }](m, "remove") {
						delete(p.agents, item.M+"/"+item.Term)
					}
				} else {
					clear(p.agents)
				}
				for _, a := range value[[]hub.Agent](m, field) {
					p.agents[a.M+"/"+a.Term] = a
				}
			case "send.state":
				rid := value[string](m, "rid")
				old := p.sends[rid]
				if old == nil || value[int64](m, "version") >= value[int64](old, "version") {
					p.sends[rid] = m
				}
			case "err":
				t.Fatalf("hub error %s", mustJSON(m))
			}
		}
	}
}
func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
func connectPhone(t *testing.T, base, origin, code string, client *http.Client, headers http.Header) *phone {
	return connectPhoneObserved(t, base, origin, code, client, headers, nil)
}

func connectPhoneObserved(t *testing.T, base, origin, code string, client *http.Client, headers http.Header, observe func([]byte)) *phone {
	t.Helper()
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	spki, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	body := strings.NewReader(mustJSON(map[string]string{"code": code, "name": "E2E phone", "publicKey": base64.RawURLEncoding.EncodeToString(spki)}))
	req, _ := http.NewRequest("POST", base+"/v1/pair", body)
	req.Header = headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	resp, e := client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	var paired map[string]string
	if e = json.NewDecoder(resp.Body).Decode(&paired); e != nil || resp.StatusCode != 200 {
		t.Fatal(resp.Status, paired, e)
	}
	c, _, e := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(base, "http")+"/v1/ws", &websocket.DialOptions{HTTPClient: client, Subprotocols: []string{"hub.v1"}, CompressionMode: websocket.CompressionContextTakeover, HTTPHeader: req.Header})
	if e != nil {
		t.Fatal(e)
	}
	c.SetReadLimit(64 << 10)
	t.Cleanup(func() { c.CloseNow() })
	p := &phone{c: c, messages: make(chan map[string]json.RawMessage, 512), errors: make(chan error, 1), agents: map[string]hub.Agent{}, sends: map[string]map[string]json.RawMessage{}, last: map[string]map[string]json.RawMessage{}}
	go func() {
		for {
			_, b, e := c.Read(context.Background())
			if e != nil {
				p.errors <- e
				return
			}
			if observe != nil {
				observe(b)
			}
			var m map[string]json.RawMessage
			if e = json.Unmarshal(b, &m); e != nil {
				p.errors <- e
				return
			}
			p.messages <- m
		}
	}()
	p.until(t, func() bool { return p.last["hello"] != nil })
	hello := p.last["hello"]
	h := sha256.Sum256(auth.Message(paired["hubId"], origin, value[string](hello, "nonce"), paired["deviceId"]))
	r, s, _ := ecdsa.Sign(rand.Reader, key, h[:])
	sig := base64.RawURLEncoding.EncodeToString(append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...))
	p.send(t, map[string]any{"t": "auth", "proto": 1, "device": paired["deviceId"], "sig": sig})
	p.until(t, func() bool { return p.last["welcome"] != nil })
	p.send(t, map[string]any{"t": "resume", "agents": map[string]any{}, "sends": map[string]any{"since": 0}})
	return p
}

func TestRealHubCoordinatorTwoMachines(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("isolated PTYs require Linux")
	}
	local, vm := testherdr.New(t), testherdr.New(t)
	local.Replay(t, inputBox(""))
	vm.Replay(t, inputBox(""))
	localPath := seedSession(t, local, "11111111-1111-1111-1111-111111111111")
	vmPath := seedSession(t, vm, "22222222-2222-2222-2222-222222222222")
	local.Report(t, "claude", "idle")
	vm.Report(t, "claude", "idle")
	dir, e := os.MkdirTemp("/tmp", "hube2e")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	binary := nativeBinary(t, "NOCLIP_BIN", dir+"/noclip", ".")
	// Only discovery and the SSH command prefix are substituted. Both coordinator
	// processes and both herdr servers are real, with disjoint HOME/XDG roots.
	binDir := filepath.Join(dir, "bin")
	write(t, binDir+"/herdr", []byte("#!/bin/sh\n[ \"$*\" = 'machine list --json' ] || exit 90\nprintf '%s\\n' '[{\"id\":\"vm\",\"name\":\"Virtual host\",\"ssh_target\":\"vm\"}]'\n"), 0700)
	envArgs := ""
	for _, v := range vm.Env {
		envArgs += " " + testherdr.Quote(v)
	}
	write(t, binDir+"/ssh", []byte("#!/bin/sh\n[ \"$1\" = vm ] || exit 91\nexec /usr/bin/env -i"+envArgs+" /bin/sh -c \"$2\"\n"), 0700)
	config := filepath.Join(dir, "noclip.toml")
	assetDir := filepath.Join(dir, "assets")
	write(t, assetDir+"/index.html", []byte("<!doctype html><title>Isolated noclip</title>"), 0600)
	cfg := "listen = \"127.0.0.1:0\"\npublic_url = \"http://127.0.0.1:8787\"\nassets = " + strconv.Quote(assetDir) + "\ncoordinator_args = [\"--herdr-session\", \"v2\"]\n"
	if embeddedCoordinators() == nil {
		native := nativeBinary(t, "NOCLIP_COORD_BIN", filepath.Join(dir, "coord-linux-"+runtime.GOARCH), "../coord")
		cfg += "coordinator_dir = " + strconv.Quote(filepath.Dir(native)) + "\n"
		if filepath.Base(native) != "coord-linux-"+runtime.GOARCH {
			dst := filepath.Join(dir, "coord-linux-"+runtime.GOARCH)
			b, e := os.ReadFile(native)
			if e != nil {
				t.Fatal(e)
			}
			write(t, dst, b, 0700)
			cfg = strings.ReplaceAll(cfg, strconv.Quote(filepath.Dir(native)), strconv.Quote(dir))
		}
	}
	write(t, config, []byte(cfg), 0600)
	socket := filepath.Join(dir, "admin.sock")
	cmd := exec.Command(binary, "serve", "--state", dir+"/state", "--admin", socket, "--config", config)
	cmd.Env = append([]string{}, local.Env...)
	for i, v := range cmd.Env {
		if strings.HasPrefix(v, "PATH=") {
			cmd.Env[i] = "PATH=" + binDir + ":/usr/bin:/bin"
		}
	}
	logFile, e := os.Create(filepath.Join(dir, "hub.log"))
	if e != nil {
		t.Fatal(e)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-wait:
		case <-time.After(15 * time.Second):
			cmd.Process.Kill()
			<-wait
		}
		logFile.Close()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	var doctor struct {
		Listen string `json:"listen"`
	}
	testherdr.Wait(t, func() bool {
		b, e := admin.Call(ctx, socket, admin.Request{Method: "doctor"})
		return e == nil && json.Unmarshal(b, &doctor) == nil && doctor.Listen != "" && !strings.HasSuffix(doctor.Listen, ":0")
	})
	base := "http://" + doctor.Listen
	for _, path := range []string{"/", "/v1/meta"} {
		r, e := http.Get(base + path)
		if e != nil {
			t.Fatal(e)
		}
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatal(path, r.Status)
		}
	}
	codeJSON, e := admin.Call(ctx, socket, admin.Request{Method: "pair"})
	if e != nil {
		t.Fatal(e)
	}
	var pair map[string]string
	json.Unmarshal(codeJSON, &pair)
	p := connectPhone(t, base, "http://127.0.0.1:8787", pair["code"], http.DefaultClient, nil)
	lk := "local/" + local.Terminal
	vk := "vm/" + vm.Terminal
	p.until(t, func() bool { return p.agents[lk].Conv != nil && p.agents[vk].Conv != nil })
	if p.agents[lk].Conv.Key == p.agents[vk].Conv.Key {
		t.Fatal("machine identities collapsed")
	}
	machines := value[[]hub.Machine](p.last["agents.snapshot"], "machines")
	if len(machines) != 2 {
		t.Fatal("missing Local/VM", machines)
	}
	p.send(t, map[string]any{"t": "conv.open", "m": "local", "key": p.agents[lk].Conv.Key})
	p.until(t, func() bool { return p.last["conv.page"] != nil })
	page := p.last["conv.page"]
	if !strings.Contains(string(page["events"]), "Synthetic Claude conversation") {
		t.Fatal("pid-discovered transcript missing", mustJSON(page))
	}
	p.send(t, map[string]any{"t": "screen.view", "m": "local", "term": local.Terminal, "on": true, "rate": "normal"})
	p.until(t, func() bool { return p.last["screen.frame"] != nil })
	var typedLatencies, statusLatencies []time.Duration
	status := func(m *testherdr.Machine, k, state string) {
		t.Helper()
		prior := p.agents[k].StateSeq
		start := time.Now()
		m.Report(t, "claude", state)
		p.until(t, func() bool { return p.agents[k].Status == state && p.agents[k].StateSeq > prior })
		statusLatencies = append(statusLatencies, time.Since(start))
	}
	// Captured Claude permission layout is parsed on the real coordinator.
	capture, e := os.ReadFile("../../testdata/collie/claude/permission-bash.txt")
	if e != nil {
		t.Fatal(e)
	}
	local.Paint(t, string(capture))
	status(local, lk, "blocked")
	p.until(t, func() bool { return p.agents[lk].Ask != nil && p.agents[lk].Ask.Parsed })
	ask := p.agents[lk].Ask
	if !ask.Options[0].Def || ask.Options[0].Role != "approve" {
		t.Fatal("option projection", ask.Options[0])
	}
	before, _ := os.ReadFile(local.Input)
	askDone := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			b, _ := os.ReadFile(local.Input)
			if len(b) > len(before) {
				if b[len(before)] != '1' {
					askDone <- fmt.Errorf("wrong Ask key %q", b[len(before):])
					return
				}
				askDone <- paint(local, inputBox(""))
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
		askDone <- fmt.Errorf("Ask key never arrived")
	}()
	p.send(t, map[string]any{"t": "send", "rid": "answer-real-01", "m": "local", "term": local.Terminal, "kind": "ask", "aim": map[string]any{"dialog": ask.ID, "hash": ask.Hash}, "payload": map[string]any{"option": "1"}})
	p.until(t, func() bool { return value[string](p.sends["answer-real-01"], "state") == "done" })
	if value[string](p.sends["answer-real-01"], "outcome") != "delivered" {
		t.Fatal(mustJSON(p.sends["answer-real-01"]))
	}
	if e := <-askDone; e != nil {
		t.Fatal(e)
	}
	status(local, lk, "idle")
	sendText := func(m *testherdr.Machine, k, path, rid, text string, after any) (renderResult, time.Time) {
		t.Helper()
		input, _ := os.ReadFile(m.Input)
		done := renderText(m, path, text, len(input))
		a := p.agents[k]
		start := time.Now()
		p.send(t, map[string]any{"t": "send", "rid": rid, "m": a.M, "term": a.Term, "kind": "text", "aim": map[string]any{"conv": a.Conv.Key, "lastPrompt": after, "dialog": nil}, "payload": map[string]any{"text": text}})
		p.until(t, func() bool { return value[string](p.sends[rid], "state") == "done" })
		r := <-done
		if r.err != nil || value[string](p.sends[rid], "outcome") != "delivered" {
			t.Fatal(r.err, mustJSON(p.sends[rid]))
		}
		typedLatencies = append(typedLatencies, r.typed.Sub(start))
		return r, start
	}
	first, _ := sendText(local, lk, localPath, "text-real-001", "first local prompt", nil)
	remoteFirst, _ := sendText(vm, vk, vmPath, "text-remote-1", "independent VM prompt", nil)
	localAfter, remoteAfter := first.prompt, remoteFirst.prompt
	for i := 0; i < 4; i++ {
		status(local, lk, "working")
		status(local, lk, "idle")
		r, _ := sendText(local, lk, localPath, fmt.Sprintf("local-probe-%02d", i), fmt.Sprintf("local latency probe %d", i), localAfter)
		localAfter = r.prompt
		status(vm, vk, "working")
		status(vm, vk, "idle")
		r, _ = sendText(vm, vk, vmPath, fmt.Sprintf("remote-probe-%02d", i), fmt.Sprintf("VM latency probe %d", i), remoteAfter)
		remoteAfter = r.prompt
	}
	// A new terminal prompt invalidates the phone's old aim; no byte may be typed.
	external, e := appendPrompt(localPath, "typed at the terminal")
	if e != nil {
		t.Fatal(e)
	}
	status(local, lk, "working")
	status(local, lk, "idle")
	input, _ := os.ReadFile(local.Input)
	p.send(t, map[string]any{"t": "send", "rid": "stale-real-01", "m": "local", "term": local.Terminal, "kind": "text", "aim": map[string]any{"conv": p.agents[lk].Conv.Key, "lastPrompt": first.prompt, "dialog": nil}, "payload": map[string]any{"text": "must not reach PTY"}})
	p.until(t, func() bool { return value[string](p.sends["stale-real-01"], "state") == "done" })
	if value[string](p.sends["stale-real-01"], "reason") != "conversation_moved" {
		t.Fatal(mustJSON(p.sends["stale-real-01"]))
	}
	after, _ := os.ReadFile(local.Input)
	if !bytes.Equal(input, after) {
		t.Fatal("stale aim typed bytes")
	}
	status(local, lk, "working")
	a := p.agents[lk]
	p.send(t, map[string]any{"t": "send", "rid": "queued-real-1", "m": "local", "term": local.Terminal, "kind": "text", "aim": map[string]any{"conv": a.Conv.Key, "lastPrompt": external, "dialog": nil}, "payload": map[string]any{"text": "queued until idle"}})
	p.until(t, func() bool { return value[string](p.sends["queued-real-1"], "state") == "queued" })
	local.Paint(t, string(capture))
	status(local, lk, "blocked")
	time.Sleep(2200 * time.Millisecond)
	blockedInput, _ := os.ReadFile(local.Input)
	if !bytes.Equal(after, blockedInput) {
		t.Fatal("blocked released queued text")
	}
	rdy := renderText(local, localPath, "queued until idle", len(after))
	local.Paint(t, inputBox(""))
	start := time.Now()
	status(local, lk, "idle")
	p.until(t, func() bool { return value[string](p.sends["queued-real-1"], "state") == "done" })
	r := <-rdy
	if r.err != nil || value[string](p.sends["queued-real-1"], "outcome") != "delivered" {
		t.Fatal(r.err, mustJSON(p.sends["queued-real-1"]))
	}
	t.Logf("turn-end → queued text typed: %s", r.typed.Sub(start))
	if p.agents[vk].Status != "idle" {
		t.Fatal("local status contaminated VM")
	}
	logLatency := func(name string, samples []time.Duration) {
		sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
		t.Logf("%s n=%d median=%s p95=%s (nearest rank, isolated local PTYs)", name, len(samples), samples[(len(samples)+1)/2-1], samples[(95*len(samples)+99)/100-1])
	}
	logLatency("client send → typed bytes observed", typedLatencies)
	logLatency("status report → client agent event", statusLatencies)
	// Shared event identity format remains the same as the transcript package.
	var events []transcript.Event
	if json.Unmarshal(page["events"], &events) != nil || len(events) == 0 {
		t.Fatal("invalid transcript events")
	}
}
