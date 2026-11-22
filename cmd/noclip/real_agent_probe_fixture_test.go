package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/testherdr"
)

const v2ForegroundCommand = `date +%s%N > foreground-start; sleep 60; date +%s%N > foreground-end; printf foreground-finished`

// The isolated test executable doubles as the hook and stdio MCP server.
func init() {
	if len(os.Args) < 3 || os.Args[0] != "/opt/probe" {
		return
	}
	switch os.Args[1] {
	case "v2-record":
		os.Exit(v2RecordHook(os.Args[2]))
	case "v15-context":
		os.Exit(v15ContextHook(os.Args[2:]))
	case "v17-command":
		os.Exit(v17Command(os.Args[2]))
	case "v2-mcp":
		os.Exit(v2ServeMCP(os.Args[2]))
	case "v2-whoami":
		marker := os.Args[2]
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for range 400 {
			if _, err := os.Stat(marker + ".go"); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		argv := []string{"/opt/noclip", "whoami"}
		if err := syscall.Exec(argv[0], argv, os.Environ()); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}

type v2Process struct {
	PID  int      `json:"pid"`
	PPID int      `json:"ppid"`
	Comm string   `json:"comm"`
	Argv []string `json:"argv"`
}

type v2ExeObservation struct {
	v2Process
	Link        string `json:"exe_link,omitempty"`
	ReadlinkErr string `json:"readlink_error,omitempty"`
	StatErr     string `json:"stat_error,omitempty"`
	Device      uint64 `json:"device,omitempty"`
	Inode       uint64 `json:"inode,omitempty"`
}

func v2ObserveExe(chain []v2Process) []v2ExeObservation {
	observed := make([]v2ExeObservation, 0, len(chain))
	for _, process := range chain {
		exe := fmt.Sprintf("/proc/%d/exe", process.PID)
		hop := v2ExeObservation{v2Process: process}
		link, err := os.Readlink(exe)
		if err != nil {
			hop.ReadlinkErr = err.Error()
		}
		hop.Link = link
		info, err := os.Stat(exe)
		if err != nil {
			hop.StatErr = err.Error()
		} else {
			stat := info.Sys().(*syscall.Stat_t)
			hop.Device, hop.Inode = uint64(stat.Dev), stat.Ino
		}
		observed = append(observed, hop)
	}
	return observed
}

func v2Ancestry(pid int) []v2Process {
	var chain []v2Process
	for pid > 0 {
		dir := fmt.Sprintf("/proc/%d", pid)
		data, err := os.ReadFile(dir + "/stat")
		if err != nil {
			break
		}
		stat := string(data)
		start, end := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
		if start < 0 || end <= start || end+2 >= len(stat) {
			break
		}
		fields := strings.Fields(stat[end+2:])
		if len(fields) < 2 {
			break
		}
		ppid, _ := strconv.Atoi(fields[1])
		cmdline, _ := os.ReadFile(dir + "/cmdline")
		var argv []string
		if len(cmdline) > 0 {
			argv = strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00")
		}
		chain = append(chain, v2Process{pid, ppid, stat[start+1 : end], argv})
		if ppid == pid || pid == 1 {
			break
		}
		pid = ppid
	}
	return chain
}

func v2FindPeer(command, marker string) []v2Process {
	dirs, _ := os.ReadDir("/proc")
	for _, dir := range dirs {
		pid, err := strconv.Atoi(dir.Name())
		if err != nil {
			continue
		}
		data, _ := os.ReadFile("/proc/" + dir.Name() + "/cmdline")
		if string(data) == "/opt/probe\x00"+command+"\x00"+marker+"\x00" {
			return v2Ancestry(pid)
		}
	}
	return nil
}

type v2HookCall struct {
	At    time.Time          `json:"at"`
	Argv  []string           `json:"argv"`
	PID   int                `json:"pid"`
	Chain []v2Process        `json:"ppid_chain"`
	Env   map[string]*string `json:"env"`
	Input json.RawMessage    `json:"stdin"`
}

func (call v2HookCall) event() string {
	var input struct {
		Event string `json:"hook_event_name"`
	}
	_ = json.Unmarshal(call.Input, &input)
	return input.Event
}

type v2HookAction struct {
	Hold     bool            `json:"hold,omitempty"`
	Output   json.RawMessage `json:"output,omitempty"`
	Stderr   string          `json:"stderr,omitempty"`
	Exit     int             `json:"exit,omitempty"`
	MaxCalls int             `json:"max_calls,omitempty"`
}

func v2Append(path string, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		panic(err)
	}
	defer file.Close()
	if _, err := file.Write(append(data, '\n')); err != nil {
		panic(err)
	}
}

func v2RecordHook(path string) int {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	status := func(kind string) {
		v2Append(path+".status", map[string]any{"at": time.Now(), "pid": os.Getpid(), "event": kind})
	}
	decoder := json.NewDecoder(os.Stdin)
	call := v2HookCall{At: time.Now(), Argv: os.Args, PID: os.Getpid(), Chain: v2Ancestry(os.Getppid()), Env: map[string]*string{}}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(key, "HERDR_") && !strings.HasPrefix(key, "CODEX_") && !strings.HasPrefix(key, "CLAUDE_") {
			continue
		}
		call.Env[key] = nil
		if key == "HERDR_PANE_ID" || strings.HasSuffix(key, "_SESSION_ID") || strings.HasSuffix(key, "_THREAD_ID") {
			call.Env[key] = &value
		}
	}
	if err := decoder.Decode(&call.Input); err != nil {
		status(err.Error())
		return 1
	}
	v2Append(path, call)
	event := call.event()
	control := path + "." + event
	action := v2ReadAction(control)
	if action.Hold {
		go func() {
			if _, err := io.Copy(io.Discard, io.MultiReader(decoder.Buffered(), os.Stdin)); err == nil {
				status("stdin EOF")
			}
		}()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for action.Hold {
			select {
			case sig := <-signals:
				status(sig.String())
				return 1
			case <-tick.C:
				action = v2ReadAction(control)
			}
		}
	}
	if action.MaxCalls > 0 && len(v2Calls(path, event)) > action.MaxCalls {
		return 0
	}
	var stdoutBytes, stderrBytes int
	if action.Output != nil {
		stdoutBytes, _ = fmt.Println(string(action.Output))
		status("wrote output")
	}
	if action.Stderr != "" {
		stderrBytes, _ = fmt.Fprintln(os.Stderr, action.Stderr)
	}
	v2Append(path+".status", map[string]any{
		"at": time.Now(), "pid": call.PID, "event": "exit", "code": action.Exit,
		"stdout_bytes": stdoutBytes, "stderr_bytes": stderrBytes,
	})
	return action.Exit
}

func v2ReadAction(path string) (action v2HookAction) {
	data, _ := os.ReadFile(path)
	_ = json.Unmarshal(data, &action)
	return action
}

func v2Action(t *testing.T, log, event string, action v2HookAction) {
	t.Helper()
	path := log + "." + event
	write(t, path+".tmp", []byte(mustJSON(action)), 0600)
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
}

func v2Lines(path string) []json.RawMessage {
	data, _ := os.ReadFile(path)
	var records []json.RawMessage
	for _, line := range strings.Split(string(data), "\n") {
		if json.Valid([]byte(line)) {
			records = append(records, json.RawMessage(line))
		}
	}
	return records
}

func v2Calls(path, event string) []v2HookCall {
	var calls []v2HookCall
	for _, line := range v2Lines(path) {
		var call v2HookCall
		if json.Unmarshal(line, &call) == nil && (event == "" || call.event() == event) {
			calls = append(calls, call)
		}
	}
	return calls
}

func v2Evidence(t *testing.T, kind string) string {
	return filepath.Join("/evidence", strings.ReplaceAll(t.Name(), "/", "-")+"-"+kind)
}

func v2Screen(t *testing.T, m *testherdr.Machine, name string) string {
	text := realScreen(m)
	write(t, v2Evidence(t, name+".txt"), []byte(text), 0600)
	return text
}

// Keep the test-side release clock independent of the CLI's hook timeout.
func v2PermissionObservation(t *testing.T, m *testherdr.Machine, log, dialog, key string, result func() json.RawMessage) {
	t.Helper()
	const event = "PermissionRequest"
	var calls []v2HookCall
	realWait(t, "held PermissionRequest hook", func() bool {
		calls = v2Calls(log, event)
		return len(calls) > 0
	})
	call := calls[0]
	t.Logf("hook = %s", mustJSON(call))
	defer func() { t.Logf("hook status = %s", v2Lines(log+".status")) }()
	hold := 2 * time.Second
	if key != "" {
		hold = 350 * time.Millisecond
	}
	// Watch for both an early dialog and an early tool result throughout the hold.
	var earlyDialog time.Duration
	var earlyResult bool
	realAwait(time.Until(call.At.Add(hold)), func() bool {
		if earlyDialog == 0 && strings.Contains(realScreen(m), dialog) {
			earlyDialog = time.Since(call.At)
		}
		earlyResult = earlyResult || result() != nil
		return false
	})
	t.Logf("holding screen (+%s), first dialog at +%s (zero means unseen), result=%t:\n%s", time.Since(call.At), earlyDialog, earlyResult, v2Screen(t, m, "holding"))
	proc := fmt.Sprintf("/proc/%d", call.PID)
	_, err := os.Stat(proc)
	if err != nil {
		t.Fatalf("permission hook did not survive to the observation: %v", err)
	}
	if key != "" {
		pressed := time.Now()
		v2Keys(t, m, key)
		var goneAt time.Duration
		// Observe the screen even if the process ends immediately.
		realAwait(2*time.Second, func() bool {
			if _, err := os.Stat(proc); os.IsNotExist(err) && goneAt == 0 {
				goneAt = time.Since(pressed)
			}
			return false
		})
		t.Logf("%s at hook +%s; process gone after %s (zero means still present); result=%s; screen:\n%s",
			key, pressed.Sub(call.At), goneAt, result(), v2Screen(t, m, "after-key"))
	}
	released := time.Now()
	v2Action(t, log, event, v2HookAction{})
	shown := realAwait(3*time.Second, func() bool { return strings.Contains(realScreen(m), dialog) })
	t.Logf("released at hook +%s; dialog=%t after %s; result before terminal answer=%s; screen:\n%s",
		released.Sub(call.At), shown, time.Since(released), result(), v2Screen(t, m, "after-release"))
	if shown {
		v2Keys(t, m, "Enter")
		realWait(t, "terminal approval result", func() bool { return result() != nil })
		t.Logf("terminal approval result = %s", result())
	}
}

func v2ForegroundStamp(t *testing.T, project, phase string, timeout time.Duration) time.Time {
	t.Helper()
	var stamp int64
	if !realAwait(timeout, func() bool {
		data, _ := os.ReadFile(filepath.Join(project, "foreground-"+phase))
		stamp, _ = strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		return stamp != 0
	}) {
		t.Fatalf("foreground command did not record %s", phase)
	}
	return time.Unix(0, stamp)
}

func v2Keys(t *testing.T, m *testherdr.Machine, keys ...string) {
	t.Helper()
	if err := m.Client.SendKeys(t.Context(), m.Pane, keys); err != nil {
		t.Fatal(err)
	}
}

func v2Text(t *testing.T, m *testherdr.Machine, text string) {
	t.Helper()
	if err := m.Client.SendText(t.Context(), m.Pane, text); err != nil {
		t.Fatal(err)
	}
}

func v2AppendConfig(t *testing.T, path, config string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, append(data, []byte("\n"+config)...), 0600)
}

func v2ServeMCP(log string) int {
	var mu sync.Mutex
	send := func(value any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Println(mustJSON(value))
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 4096), 1<<20)
	for in.Scan() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil {
			continue
		}
		v2Append(log, json.RawMessage(in.Bytes()))
		if msg.Method == "notifications/claude/channel/permission_request" {
			go func(params json.RawMessage) {
				var request struct {
					ID string `json:"request_id"`
				}
				_ = json.Unmarshal(params, &request)
				for range 1000 {
					data, err := os.ReadFile(log + "." + request.ID)
					if err == nil {
						behavior := strings.TrimSpace(string(data))
						send(map[string]any{"jsonrpc": "2.0", "method": "notifications/claude/channel/permission", "params": map[string]string{"request_id": request.ID, "behavior": behavior}})
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			}(msg.Params)
		}
		if msg.ID == nil {
			continue
		}
		var result any = map[string]any{}
		switch msg.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-03-26", "serverInfo": map[string]string{"name": "fixture", "version": "1.0.0"},
				"capabilities": map[string]any{"tools": map[string]any{}, "experimental": map[string]any{"claude/channel": map[string]any{}, "claude/channel/permission": map[string]any{}}}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "fixture", "description": "Return a fixture sentinel", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}}}}
		case "tools/call":
			result = map[string]any{"content": []map[string]string{{"type": "text", "text": "MCP tool ran"}}}
		}
		send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
	}
	return 0
}
