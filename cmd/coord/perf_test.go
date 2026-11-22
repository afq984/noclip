package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript/conv"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/pprof"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Opt-in Linux measurement, never connected to the user's herdr or transcripts.
// NOCLIP_PERF_MEASURE=/tmp/before NOCLIP_PERF_SUMMARIES=1 go test ./cmd/coord
//
//	-run '^TestCoordinatorIdleMeasurement$' -v -count=1
//
// The client keeps agents, transcript and debug text-hash watches open. Optional
// 1 Hz summaries model explicit history requests; the hub has no summary timer.
func TestCoordinatorIdleMeasurement(t *testing.T) {
	prefix := os.Getenv("NOCLIP_PERF_MEASURE")
	if prefix == "" {
		t.Skip("opt-in /proc and CPU profile measurement")
	}
	if e := os.Remove(prefix + ".pprof.ready"); e != nil && !os.IsNotExist(e) {
		t.Fatal(e)
	}
	m := testherdr.New(t)
	for i := 1; i < 8; i++ {
		m.Call(t, "workspace.create", map[string]any{"cwd": m.Home, "label": fmt.Sprint("idle-", i)}, nil)
	}
	m.Report(t, "claude", "working")
	for _, dir := range []string{".claude/projects/synthetic", ".claude/sessions", "proc/1"} {
		if e := os.MkdirAll(filepath.Join(m.Home, dir), 0700); e != nil {
			t.Fatal(e)
		}
	}
	key := "claude/00000000-0000-4000-8000-000000000033"
	path := filepath.Join(m.Home, ".claude/projects/synthetic/00000000-0000-4000-8000-000000000033.jsonl")
	f, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	w := bufio.NewWriter(f)
	fmt.Fprintln(w, `{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"content":"Synthetic prompt"}}`)
	row := `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","message":{"content":[{"type":"text","text":"` + strings.Repeat("x", 16<<10) + `"}]}}` + "\n"
	for n := 0; n < 33<<20; n += len(row) {
		w.WriteString(row)
	}
	w.Flush()
	f.Close()
	os.WriteFile(filepath.Join(m.Home, ".claude/sessions/1.json"), []byte(`{"pid":1,"sessionId":"00000000-0000-4000-8000-000000000033","procStart":"42"}`), 0600)
	os.WriteFile(filepath.Join(m.Home, "proc/1/stat"), []byte("1 (synthetic) S "+strings.Repeat("0 ", 18)+"42"), 0600)
	cmd := exec.Command(os.Args[0], "-test.run=^TestCoordinatorProfileChild$")
	cmd.Env = append(m.Env, "NOCLIP_PERF_CHILD="+m.Home, "NOCLIP_PERF_SOCKET="+m.Client.Socket, "NOCLIP_PERF_PANE="+m.Pane, "NOCLIP_PERF_PROFILE="+prefix+".pprof")
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { in.Close(); cmd.Process.Kill(); cmd.Wait() })
	enc, dec := json.NewEncoder(in), json.NewDecoder(out)
	request := func(id, method string, p any) {
		if e := enc.Encode(proto.Request{ID: id, Method: method, Params: proto.JSON(p)}); e != nil {
			t.Fatal(e)
		}
	}
	until := func(id string, stream bool) proto.Frame {
		for {
			var f proto.Frame
			if e := dec.Decode(&f); e != nil {
				t.Fatal(e)
			}
			if f.Error != nil {
				t.Fatal(f.Error)
			}
			if f.ID == id || stream && f.Stream == id {
				return f
			}
		}
	}
	request("agents", "agents.watch", struct{}{})
	until("agents", true)
	request("text", "herdr.watch", struct{}{})
	until("text", true)
	request("tail", "transcript.read", map[string]any{"key": key, "mode": "tail"})
	var tail conv.Reply
	json.Unmarshal(until("tail", false).Result, &tail)
	request("watch", "transcript.watch", map[string]any{"key": key, "cursor": tail.Cursor})
	until("watch", true)
	request("warm", "transcript.summaries", coordapi.SummariesParams{Keys: []string{key}})
	until("warm", false)
	time.Sleep(2 * time.Second)
	if e := cmd.Process.Signal(syscall.SIGUSR1); e != nil {
		t.Fatal(e)
	}
	testherdr.Wait(t, func() bool { _, e := os.Stat(prefix + ".pprof.ready"); return e == nil })
	start := procUsage(t, cmd.Process.Pid)
	begin := time.Now()
	for i := 0; i < 30; i++ {
		if os.Getenv("NOCLIP_PERF_SUMMARIES") != "" {
			request("summary", "transcript.summaries", coordapi.SummariesParams{Keys: []string{key}})
			until("summary", false)
		}
		time.Sleep(time.Until(begin.Add(time.Duration(i+1) * time.Second)))
	}
	end := procUsage(t, cmd.Process.Pid)
	seconds := time.Since(begin).Seconds()
	hzRaw, e := exec.Command("getconf", "CLK_TCK").Output()
	if e != nil {
		t.Fatal(e)
	}
	hz, _ := strconv.ParseFloat(strings.TrimSpace(string(hzRaw)), 64)
	result := fmt.Sprintf("CPU %.3f%%; rchar %.1f KiB/s; syscr %.1f/s; read_bytes %.1f KiB/s; elapsed %.2fs\n", float64(end[0]-start[0])/hz/seconds*100, float64(end[1]-start[1])/seconds/1024, float64(end[2]-start[2])/seconds, float64(end[3]-start[3])/seconds/1024, seconds)
	t.Log(result)
	if e := os.WriteFile(prefix+".txt", []byte(result), 0600); e != nil {
		t.Fatal(e)
	}
	in.Close()
	// Drain stream completion frames so EOF can stop profiling cleanly.
	for {
		var f proto.Frame
		if dec.Decode(&f) != nil {
			break
		}
	}
	if e := cmd.Wait(); e != nil {
		t.Fatal(e)
	}
}

func TestCoordinatorProfileChild(t *testing.T) {
	home := os.Getenv("NOCLIP_PERF_CHILD")
	if home == "" {
		t.Skip("measurement subprocess")
	}
	f, e := os.Create(os.Getenv("NOCLIP_PERF_PROFILE"))
	if e != nil {
		t.Fatal(e)
	}
	start := make(chan os.Signal, 1)
	signal.Notify(start, syscall.SIGUSR1)
	go func() {
		<-start
		if e := pprof.StartCPUProfile(f); e != nil {
			panic(e)
		}
		if e := os.WriteFile(os.Getenv("NOCLIP_PERF_PROFILE")+".ready", nil, 0600); e != nil {
			panic(e)
		}
	}()
	r := conv.Resolver{Home: home, Proc: filepath.Join(home, "proc"), ProcessInfo: func(_ context.Context, pane string) ([]conv.Process, error) {
		if pane == os.Getenv("NOCLIP_PERF_PANE") {
			return []conv.Process{{PID: 1, Name: "claude"}}, nil
		}
		return nil, nil
	}}
	s := &server{debug: true, transcripts: &r, client: herdrsock.Client{Socket: os.Getenv("NOCLIP_PERF_SOCKET")}, writer: proto.Writer{Encoder: json.NewEncoder(os.Stdout)}, active: map[string]context.CancelFunc{}}
	e = s.serve(os.Stdin)
	pprof.StopCPUProfile()
	f.Close()
	if e != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func procUsage(t *testing.T, pid int) [4]uint64 {
	t.Helper()
	b, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if e != nil {
		t.Fatal(e)
	}
	fields := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	u, _ := strconv.ParseUint(fields[11], 10, 64)
	s, _ := strconv.ParseUint(fields[12], 10, 64)
	out := [4]uint64{u + s}
	b, e = os.ReadFile(fmt.Sprintf("/proc/%d/io", pid))
	if e != nil {
		t.Fatal(e)
	}
	for _, line := range strings.Split(string(b), "\n") {
		var key string
		var n uint64
		fmt.Sscanf(line, "%s %d", &key, &n)
		switch key {
		case "rchar:":
			out[1] = n
		case "syscr:":
			out[2] = n
		case "read_bytes:":
			out[3] = n
		}
	}
	return out
}
