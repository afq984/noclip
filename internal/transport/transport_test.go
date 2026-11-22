package transport_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/transport"
)

var binary string

// testBinary resolves paths supplied by Bazel's $(rootpath) expansion without
// adding a Bazel-only Go dependency. Plain go test keeps its usual PATH behavior.
func testBinary(name string) string {
	path := os.Getenv(name)
	if path != "" && !filepath.IsAbs(path) && os.Getenv("TEST_SRCDIR") != "" {
		path = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), path)
	}
	return path
}

func TestMain(m *testing.M) {
	if binary = testBinary("NOCLIP_COORD_BIN"); binary != "" {
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("/tmp", "hb")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binary = filepath.Join(dir, "coord")
	cmd := exec.Command("go", "build", "-buildvcs=false", "-o", binary, "../../cmd/coord")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build: %v\n%s", err, out)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type machine struct {
	home, socket string
	env          []string
	cfg          transport.Config
}

func temp(t *testing.T) string {
	t.Helper()
	p, e := os.MkdirTemp("/tmp", "hb")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { os.RemoveAll(p) })
	return p
}
func newMachine(t *testing.T) *machine {
	t.Helper()
	home := temp(t)
	env := []string{"HOME=" + home, "PATH=/usr/bin:/bin", "SHELL=/bin/sh", "TERM=xterm-256color"}
	for _, k := range []string{"CONFIG_HOME", "CACHE_HOME", "DATA_HOME", "STATE_HOME", "RUNTIME_DIR"} {
		env = append(env, "XDG_"+k+"="+home+"/"+strings.ToLower(k))
	}
	config := home + "/config_home/herdr"
	if err := os.MkdirAll(config, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config+"/config.toml", []byte("onboarding = false\n[update]\nversion_check = false\nmanifest_check = false\n[terminal]\ndefault_shell = '/bin/sh'\nshell_mode = 'non_login'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	m := &machine{home: home, socket: config + "/sessions/test/herdr.sock", env: env}
	// --session explicitly selects this endpoint. 0.9.5 has no --socket flag.
	if len(m.socket) >= 108 {
		t.Fatal("socket too long")
	}
	herdr := testBinary("NOCLIP_HERDR_BIN")
	if herdr == "" {
		var err error
		herdr, err = exec.LookPath("herdr")
		if err != nil {
			t.Skip("herdr 0.9.5 not on PATH; set NOCLIP_HERDR_BIN to its binary")
		}
	}
	if _, err := os.Stat(herdr); err != nil {
		t.Fatalf("herdr binary: %v", err)
	}
	log, err := os.Create(home + "/herdr.log")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(herdr, "--session", "test", "server")
	cmd.Env = env
	cmd.Dir = home
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err = cmd.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); cmd.Wait(); log.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := herdrsock.Client{Socket: m.socket}
	for {
		if _, err = client.Call(ctx, "ping", map[string]any{}); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			data, _ := os.ReadFile(home + "/herdr.log")
			t.Fatalf("herdr startup: %v\n%s", err, data)
		case <-time.After(20 * time.Millisecond):
		}
	}
	m.cfg = transport.Config{Binary: binary, Prefix: append(append([]string{"/usr/bin/env", "-i"}, env...), "/bin/sh", "-c"), Args: []string{"--debug", "--herdr-session", "test"}, Stderr: os.Stderr}
	return m
}
func connect(t *testing.T, cfg transport.Config) (*transport.Client, transport.Bootstrap) {
	t.Helper()
	lifetime, stop := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(stop)
	c, b, e := transport.Connect(lifetime, cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { c.Close() })
	return c, b
}
func call(t *testing.T, c *transport.Client, method string, params any) json.RawMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var raw json.RawMessage
	if e := c.Call(ctx, method, params, &raw); e != nil {
		t.Fatalf("%s: %v", method, e)
	}
	return raw
}
func herdr(t *testing.T, c *transport.Client, method string, params any) json.RawMessage {
	t.Helper()
	return call(t, c, "herdr.call", map[string]any{"method": method, "params": params})
}
func open(t *testing.T, c *transport.Client, method string, params any) *transport.Stream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s, e := c.Open(ctx, method, params)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(s.Cancel)
	return s
}
func recv(t *testing.T, s *transport.Stream) proto.Frame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	f, e := s.Recv(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if f.Error != nil {
		t.Fatal(f.Error)
	}
	if f.Done {
		t.Fatal("unexpected stream end")
	}
	return f
}
func until(t *testing.T, s *transport.Stream, match func(json.RawMessage) bool) proto.Frame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var seq uint64
	for {
		f, e := s.Recv(ctx)
		if e != nil {
			t.Fatalf("waiting for event: %v", e)
		}
		if f.Error != nil {
			t.Fatal(f.Error)
		}
		if f.Seq <= seq {
			t.Fatal("unordered stream")
		}
		seq = f.Seq
		if match(f.Data) {
			return f
		}
	}
}
func contains(word string) func(json.RawMessage) bool {
	return func(b json.RawMessage) bool { return strings.Contains(string(b), word) }
}
func metrics(t *testing.T, label string, ds []time.Duration) {
	t.Helper()
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	t.Logf("%s n=%d median=%s p95=%s", label, len(ds), ds[len(ds)/2], ds[(len(ds)*95+99)/100-1])
}
func roundTrips(t *testing.T, c *transport.Client) {
	t.Helper()
	var ds []time.Duration
	for i := 0; i < 30; i++ {
		start := time.Now()
		herdr(t, c, "agent.list", map[string]any{})
		ds = append(ds, time.Since(start))
	}
	metrics(t, "agent.list round trip", ds)
}

func TestFakeMachine(t *testing.T) {
	m := newMachine(t)
	c, b := connect(t, m.cfg)
	if !b.Uploaded {
		t.Fatal("first connect must upload")
	}
	t.Logf("cold connect %s (%s)", b.Duration, b.Platform)
	raw := call(t, c, "hello", map[string]any{})
	t.Logf("hello %s", raw)
	var hello struct {
		Build    string `json:"build_id"`
		Protocol int    `json:"protocol"`
		Herdr    struct {
			Running  bool   `json:"running"`
			Version  string `json:"version"`
			Protocol int    `json:"protocol"`
			Socket   string `json:"socket"`
		} `json:"herdr"`
	}
	if e := json.Unmarshal(raw, &hello); e != nil {
		t.Fatal(e)
	}
	if hello.Build != b.Hash || hello.Protocol != proto.Version || !hello.Herdr.Running || hello.Herdr.Version != "0.9.5" || hello.Herdr.Protocol != 22 || hello.Herdr.Socket != m.socket {
		t.Fatalf("bad hello: %s", raw)
	}
	for _, method := range []string{"agent.list", "pane.list"} {
		herdr(t, c, method, map[string]any{})
	}

	// Preserve the observed 0.9.5 protocol conflicts as executable evidence.
	for _, subscription := range []map[string]any{{"type": "pane.output_changed", "pane_id": "x"}, {"type": "pane.agent_status_changed"}} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := c.Call(ctx, "herdr.call", map[string]any{"method": "events.subscribe", "params": map[string]any{"subscriptions": []map[string]any{subscription}}}, nil)
		cancel()
		var api *proto.Error
		if !errors.As(err, &api) || api.Code != "invalid_request" {
			t.Fatalf("subscription %v: %v", subscription, err)
		}
		t.Logf("subscription %s error %s", proto.JSON(subscription), proto.JSON(api))
	}
	roundTrips(t, c)
	var wg sync.WaitGroup
	errs := make(chan error, 24)
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			errs <- c.Call(ctx, "herdr.call", map[string]any{"method": "pane.list", "params": map[string]any{}}, nil)
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	exerciseWatch(t, c, m.home)
	exerciseTail(t, c, m.home)
	cache := m.home + "/.cache/noclip/coord-" + b.Hash
	stat, e := os.Stat(cache)
	if e != nil {
		t.Fatal(e)
	}
	c.Close()
	c2, b2 := connect(t, m.cfg)
	if b2.Uploaded {
		t.Fatal("cache hit uploaded")
	}
	after, e := os.Stat(cache)
	if e != nil {
		t.Fatal(e)
	}
	if !os.SameFile(stat, after) || !stat.ModTime().Equal(after.ModTime()) {
		t.Fatal("cache replaced on reuse")
	}
	t.Logf("warm connect %s", b2.Duration)
	s := open(t, c2, "herdr.watch", map[string]any{})
	if !contains("snapshot")(recv(t, s).Data) {
		t.Fatal("snapshot missing")
	}
	if e = c2.Kill(); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		_, e = s.Recv(ctx)
		if e != nil {
			break
		}
	}
	if !errors.Is(e, transport.ErrDisconnected) {
		t.Fatalf("disconnect: %v", e)
	}
	if e = c2.Call(ctx, "hello", map[string]any{}, nil); !errors.Is(e, transport.ErrDisconnected) {
		t.Fatalf("call after disconnect: %v", e)
	}
	c3, _ := connect(t, m.cfg)
	fresh := open(t, c3, "herdr.watch", map[string]any{})
	if !contains("snapshot")(recv(t, fresh).Data) {
		t.Fatal("reconnect did not snapshot")
	}
}

func exerciseWatch(t *testing.T, c *transport.Client, home string) {
	t.Helper()
	s := open(t, c, "herdr.watch", map[string]any{})
	first := recv(t, s)
	if !contains("snapshot")(first.Data) {
		t.Fatalf("first frame %s", first.Data)
	}
	start := time.Now()
	created := herdr(t, c, "workspace.create", map[string]any{"label": "test", "cwd": home})
	until(t, s, contains("pane_created"))
	t.Logf("pane creation event %s", time.Since(start))
	var workspace struct {
		Root struct {
			ID string `json:"pane_id"`
		} `json:"root_pane"`
	}
	if e := json.Unmarshal(created, &workspace); e != nil {
		t.Fatal(e)
	}
	id := workspace.Root.ID
	if id == "" {
		t.Fatalf("no pane: %s", created)
	}

	var ds []time.Duration
	for i := 0; i < 5; i++ {
		state := "working"
		if i%2 == 1 {
			state = "blocked"
		}
		start = time.Now()
		response := herdr(t, c, "pane.report_agent", map[string]any{"pane_id": id, "source": "test", "agent": "codex", "state": state, "seq": i + 1})
		if i == 0 {
			t.Logf("report_agent %s", response)
		}
		until(t, s, func(b json.RawMessage) bool { return contains("pane.agent_status_changed")(b) && contains(state)(b) })
		ds = append(ds, time.Since(start))
	}
	metrics(t, "status event delivery (request to receive)", ds)
	start = time.Now()
	if raw := herdr(t, c, "pane.send_text", map[string]any{"pane_id": id, "text": "printf hub-output"}); !contains(`"type":"ok"`)(raw) {
		t.Fatalf("send_text: %s", raw)
	}
	if raw := herdr(t, c, "pane.send_keys", map[string]any{"pane_id": id, "keys": []string{"enter"}}); !contains(`"type":"ok"`)(raw) {
		t.Fatalf("send_keys: %s", raw)
	}
	var screen struct {
		Read struct {
			Text string `json:"text"`
		} `json:"read"`
	}
	// Sending Enter acknowledges input, not shell execution. Wait for actual
	// output before hashing, otherwise a fast test can read the old prompt.
	deadline := time.Now().Add(5 * time.Second)
	for {
		output := herdr(t, c, "pane.read", map[string]any{"pane_id": id, "format": "text", "source": "visible"})
		if err := json.Unmarshal(output, &screen); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(screen.Read.Text, "\nhub-output") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("output missing: %s", output)
		}
		time.Sleep(20 * time.Millisecond)
	}
	sum := sha256.Sum256([]byte(screen.Read.Text))
	hash := hex.EncodeToString(sum[:])
	until(t, s, func(b json.RawMessage) bool { return contains("pane_output_changed")(b) && contains(hash)(b) })
	t.Logf("output hash delivery %s", time.Since(start))
	herdr(t, c, "pane.close", map[string]any{"pane_id": id})
	until(t, s, contains("pane_closed"))
	// A closed pane must not break the merged watch.
	time.Sleep(300 * time.Millisecond)
	created = herdr(t, c, "workspace.create", map[string]any{"label": "after-close", "cwd": home})
	until(t, s, contains("pane_created"))
	if len(created) == 0 {
		t.Fatal("empty create")
	}
	result := call(t, c, "cancel", map[string]string{"id": s.ID})
	if !contains("true")(result) {
		t.Fatalf("cancel: %s", result)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		f, e := s.Recv(ctx)
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		if f.Done {
			break
		}
	}
}
func exerciseTail(t *testing.T, c *transport.Client, home string) {
	t.Helper()
	path := home + "/tail"
	if e := os.WriteFile(path, []byte("skip"), 0600); e != nil {
		t.Fatal(e)
	}
	s := open(t, c, "file.tail", map[string]any{"path": path, "offset": 4})
	appendText := func(text string) {
		t.Helper()
		f, e := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if e != nil {
			t.Fatal(e)
		}
		_, e = f.WriteString(text)
		f.Close()
		if e != nil {
			t.Fatal(e)
		}
	}
	chunk := func(want string, offset int64) {
		t.Helper()
		f := recv(t, s)
		var d struct {
			Offset int64  `json:"offset"`
			Data   string `json:"data_b64"`
		}
		if e := json.Unmarshal(f.Data, &d); e != nil {
			t.Fatal(e)
		}
		b, e := base64.StdEncoding.DecodeString(d.Data)
		if e != nil || string(b) != want || d.Offset != offset {
			t.Fatalf("chunk %s expected %q at %d", f.Data, want, offset)
		}
	}
	appendText("first\n")
	chunk("first\n", 4)
	appendText("partial")
	chunk("partial", 10)
	if e := os.Truncate(path, 0); e != nil {
		t.Fatal(e)
	}
	until(t, s, contains("truncated"))
	appendText("new")
	chunk("new", 0)
	replacement := path + ".new"
	if e := os.WriteFile(replacement, []byte("replacement"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Rename(replacement, path); e != nil {
		t.Fatal(e)
	}
	until(t, s, contains("replaced"))
	chunk("replacement", 0)
	s.Cancel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, e := s.Recv(ctx); !errors.Is(e, context.Canceled) {
		t.Fatalf("cancelled tail: %v", e)
	}
}

func TestSlowStreamDoesNotBlockCalls(t *testing.T) {
	home := temp(t)
	cfg := transport.Config{Binary: binary, Prefix: []string{"/usr/bin/env", "-i", "HOME=" + home, "PATH=/usr/bin:/bin", "/bin/sh", "-c"}, Args: []string{"--debug", "--herdr-socket", home + "/missing.sock"}}
	c, _ := connect(t, cfg)
	path := home + "/large"
	if e := os.WriteFile(path, make([]byte, 8<<20), 0600); e != nil {
		t.Fatal(e)
	}
	slow := open(t, c, "file.tail", map[string]any{"path": path})
	// Leave the tail unread beyond its bounded queue, then ensure an unrelated
	// request still receives a reply over the same pipe.
	time.Sleep(250 * time.Millisecond)
	call(t, c, "hello", map[string]any{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		_, e := slow.Recv(ctx)
		if e != nil {
			if !errors.Is(e, transport.ErrSlowConsumer) {
				t.Fatalf("slow stream: %v", e)
			}
			break
		}
	}
}
