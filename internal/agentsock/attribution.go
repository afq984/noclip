package agentsock

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/redact"
)

type image struct {
	dev, ino uint64
}

type process struct {
	pid, parent int
	start       uint64
	image       image
	comm        string
	name        string
	exeName     string
	argv        []string
	argvCapped  bool
}

func readProcess(pid int) (process, error) {
	dir := "/proc/" + strconv.Itoa(pid)
	stat, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return process{}, err
	}
	return parseProcess(pid, dir, string(stat))
}

// ProcessStart returns the kernel start time used to identify attributed agents.
func ProcessStart(pid int) uint64 {
	if pid <= 1 {
		return 0
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0
	}
	p, _ := parseProcessStat(pid, string(stat))
	return p.start
}

func parseProcessStat(pid int, stat string) (process, error) {
	begin := strings.IndexByte(stat, '(')
	end := strings.LastIndexByte(stat, ')')
	if begin < 0 || end <= begin {
		return process{}, fmt.Errorf("invalid process stat")
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) < 20 {
		return process{}, fmt.Errorf("short process stat")
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return process{}, err
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return process{}, err
	}
	return process{pid: pid, parent: ppid, start: start, comm: stat[begin+1 : end]}, nil
}

func parseProcess(pid int, dir, stat string) (process, error) {
	p, err := parseProcessStat(pid, stat)
	if err != nil {
		return process{}, err
	}
	var exe syscall.Stat_t
	if syscall.Stat(dir+"/exe", &exe) == nil {
		p.image = image{uint64(exe.Dev), exe.Ino}
	}
	if target, err := os.Readlink(dir + "/exe"); err == nil {
		p.exeName = filepath.Base(strings.TrimSuffix(target, " (deleted)"))
	}
	if file, err := os.Open(dir + "/cmdline"); err == nil {
		const argvLimit = 4096
		data, err := io.ReadAll(io.LimitReader(file, argvLimit))
		file.Close()
		p.argvCapped = err != nil || len(data) == argvLimit
		if end := strings.LastIndexByte(string(data), 0); end >= 0 {
			p.argv = strings.Split(string(data[:end]), "\x00")
			p.name = filepath.Base(p.argv[0])
		}
	}
	return p, nil
}

func (p process) codex() bool { return p.name == "codex" || p.exeName == "codex" }

func (p process) agy() bool { return agentwire.IsAgyName(p.name) || agentwire.IsAgyName(p.exeName) }

func (p process) daemon() bool {
	return p.codex() && slices.Contains(p.argv[min(1, len(p.argv)):], "app-server")
}

type agyArgs struct {
	subcommand string
	settings   *string
	sandbox    bool
	malformed  bool
}

func parseAgyArgs(args []string) (parsed agyArgs) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			parsed.subcommand = arg
			break
		}
		flag, value, inline := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		switch flag {
		// Value-taking global flags from Antigravity 1.5.23's --help.
		case "add-dir", "agent", "conversation", "effort", "input-format", "json-schema",
			"log-file", "mode", "model", "output-format", "p", "print", "print-timeout", "project",
			"prompt", "i", "prompt-interactive", "r", "resume", "settings":
			if !inline {
				i++
				if i == len(args) {
					parsed.malformed = true
					return parsed
				}
				value = args[i]
			}
			if flag == "settings" {
				parsed.settings = &value
			}
		case "sandbox":
			if !inline {
				parsed.sandbox = true
				continue
			}
			var err error
			parsed.sandbox, err = strconv.ParseBool(value)
			parsed.malformed = parsed.malformed || err != nil
		}
	}
	return parsed
}

func agySandboxSetting(data []byte) (mode string, valid bool) {
	var settings *struct {
		EnableTerminalSandbox *bool `json:"enableTerminalSandbox"`
	}
	if json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &settings) != nil || settings == nil {
		return "", false
	}
	if settings.EnableTerminalSandbox == nil {
		return "", true
	}
	if *settings.EnableTerminalSandbox {
		return "sandbox", true
	}
	return "plain", true
}

func (p process) agyMode(readFile func(string) ([]byte, error)) string {
	if p.pid == 0 {
		return ""
	}
	args := parseAgyArgs(p.argv[min(1, len(p.argv)):])
	if args.malformed {
		return ""
	}
	if args.settings != nil {
		value := *args.settings
		data := []byte(value)
		if !strings.HasPrefix(strings.TrimSpace(value), "{") {
			if !filepath.IsAbs(value) {
				// Keep relative paths relative to the actual process directory,
				// including paths that begin with ../.
				value = fmt.Sprintf("/proc/%d/cwd/%s", p.pid, value)
			}
			var err error
			data, err = readFile(value)
			if err != nil {
				return ""
			}
		}
		mode, valid := agySandboxSetting(data)
		if !valid {
			return ""
		}
		if mode != "" && !args.sandbox {
			return mode
		}
	}
	if args.sandbox {
		return "sandbox"
	}
	environ, err := readFile(fmt.Sprintf("/proc/%d/environ", p.pid))
	if err != nil {
		return ""
	}
	for entry := range bytes.SplitSeq(environ, []byte{0}) {
		home, ok := bytes.CutPrefix(entry, []byte("HOME="))
		if !ok || !filepath.IsAbs(string(home)) {
			continue
		}
		data, err := readFile(filepath.Join(string(home), ".gemini", "antigravity-cli", "settings.json"))
		if errors.Is(err, os.ErrNotExist) {
			return "plain"
		}
		mode, valid := agySandboxSetting(data)
		if err != nil || !valid {
			return ""
		}
		if mode != "" {
			return mode
		}
		return "plain"
	}
	return ""
}

func readAgyModeFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("Antigravity mode needs a regular file")
	}
	const max = 4 << 20
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if len(data) > max {
		return nil, errors.New("Antigravity mode file exceeds the read limit")
	}
	return data, err
}

func anchorName(kind, name string) bool {
	return name == kind || kind == "agy" && agentwire.IsAgyName(name)
}

func (p process) isAnchor(kind string) bool {
	if !anchorName(kind, p.name) || p.image == (image{}) || p.daemon() {
		return false
	}
	switch kind {
	case "claude":
		return true
	case "codex":
		return !p.argvCapped
	case "agy":
		if p.argvCapped || !agentwire.IsAgyName(p.comm) {
			return false
		}
		switch parseAgyArgs(p.argv[min(1, len(p.argv)):]).subcommand {
		case "acp", "agent", "agents", "changelog", "conversations", "help", "install", "mcp",
			"mic-serve", "models", "plugin", "plugins", "remote-control", "update", "usage":
			return false
		}
		return true
	}
	return false
}

func selectAnchor(kind string, procs []herdrsock.Process, read func(int) (process, error)) (process, error) {
	var oldest process
	for _, p := range procs {
		name := p.Name
		if len(p.Argv) > 0 {
			name = filepath.Base(p.Argv[0])
		}
		if !anchorName(kind, name) {
			continue
		}
		current, err := read(p.PID)
		if err != nil {
			return process{}, err
		}
		if current.isAnchor(kind) && (oldest.pid == 0 || current.start < oldest.start || current.start == oldest.start && current.pid < oldest.pid) {
			oldest = current
		}
	}
	return oldest, nil
}

// ForegroundProcess uses the same process selection as hook attribution.
func ForegroundProcess(kind string, procs []herdrsock.Process) (pid int, start uint64, err error) {
	p, err := selectAnchor(kind, procs, readProcess)
	return p.pid, p.start, err
}

// AgyMode uses the same foreground anchor selection as the socket.
func AgyMode(procs []herdrsock.Process) string {
	p, err := selectAnchor("agy", procs, readProcess)
	if err != nil {
		return ""
	}
	return p.agyMode(readAgyModeFile)
}

type anchor struct {
	process                 process
	term, label, name, kind string
}

type processKey struct {
	pid   int
	start uint64
}

type attribution struct {
	client     herdrsock.Identity
	mu         sync.Mutex
	refreshing chan struct{}
	refreshed  time.Time
	anchors    map[int]anchor
	misses     map[processKey]time.Time
}

func (a *attribution) list(ctx context.Context, after time.Time) (map[int]anchor, bool) {
	a.mu.Lock()
	if time.Since(a.refreshed) < time.Second && !a.refreshed.Before(after) {
		anchors := a.anchors
		a.mu.Unlock()
		return anchors, true
	}
	if pending := a.refreshing; pending != nil {
		a.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, false
		case <-pending:
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.anchors, time.Since(a.refreshed) < time.Second && !a.refreshed.Before(after)
	}
	pending := make(chan struct{})
	a.refreshing = pending
	a.mu.Unlock()

	anchors, err := a.load(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refreshing = nil
	close(pending)
	if err != nil || ctx.Err() != nil {
		return nil, false
	}
	a.refreshed, a.anchors = time.Now(), anchors
	return anchors, true
}

func (a *attribution) load(ctx context.Context) (map[int]anchor, error) {
	agents, err := a.client.AgentList(ctx)
	if err != nil {
		return nil, err
	}
	panes, err := a.client.PaneList(ctx)
	if err != nil {
		return nil, err
	}
	labels := make(map[string]string, len(panes))
	for _, p := range panes {
		labels[p.ID] = redact.Text(p.Label)
	}
	anchors := make(map[int]anchor)
	for _, agent := range agents {
		if agent.Agent != "claude" && agent.Agent != "codex" && agent.Agent != "agy" {
			continue
		}
		procs, err := a.client.ProcessInfo(ctx, agent.Pane)
		if err != nil {
			return nil, err
		}
		oldest, err := selectAnchor(agent.Agent, procs, readProcess)
		if err != nil {
			return nil, err
		}
		if oldest.pid != 0 {
			anchors[oldest.pid] = anchor{process: oldest, term: agent.Terminal, label: labels[agent.Pane], name: redact.Text(agent.Name), kind: agent.Agent}
		}
	}
	return anchors, nil
}

func (a *attribution) identify(ctx context.Context, pid int, exited func() bool) agentwire.Attribution {
	p, err := readProcess(pid)
	if err != nil {
		return agentwire.Attribution{}
	}
	key := processKey{pid, p.start}
	a.mu.Lock()
	cached := time.Now().Before(a.misses[key])
	a.mu.Unlock()
	if cached {
		return agentwire.Attribution{}
	}
	anchors, _ := a.list(ctx, time.Time{})
	who := walk(pid, anchors, readProcess, exited)
	if who.Term != "" || who.Daemon {
		return who
	}
	// Startup hooks can arrive just before herdr classifies the pane.
	after := time.Now()
	timer := time.NewTimer(650 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return who
	case <-timer.C:
	}
	anchors, fresh := a.list(ctx, after)
	who = walk(pid, anchors, readProcess, exited)
	if fresh && who.Term == "" && !who.Daemon {
		a.mu.Lock()
		if a.misses == nil || len(a.misses) >= 256 {
			a.misses = make(map[processKey]time.Time)
		}
		a.misses[key] = time.Now().Add(time.Second)
		a.mu.Unlock()
	}
	return who
}

func walk(pid int, anchors map[int]anchor, read func(int) (process, error), exited func() bool) agentwire.Attribution {
	var path []process
	for pid > 1 && len(path) < 64 {
		p, err := read(pid)
		if err != nil || (len(path) > 0 && p.start > path[len(path)-1].start) {
			break
		}
		if p.daemon() && !exited() {
			return agentwire.Attribution{Daemon: true}
		}
		if len(path) == 0 && p.argvCapped && p.codex() {
			return agentwire.Attribution{}
		}
		path = append(path, p)
		if a, ok := anchors[pid]; ok && !(a.kind == "codex" && p.argvCapped) && (a.kind != "agy" || p.isAnchor("agy")) && a.process.start == p.start && p.image != (image{}) && a.process.image == p.image {
			for _, step := range path {
				check, err := read(step.pid)
				if err != nil || check.start != step.start {
					return agentwire.Attribution{}
				}
			}
			if exited() {
				return agentwire.Attribution{}
			}
			who := agentwire.Attribution{Term: a.term, Kind: a.kind, Label: a.label, AgentName: a.name, AgentPID: p.pid, AgentStart: p.start, Direct: len(path) == 2}
			if a.kind == "agy" {
				who.AgyMode = p.agyMode(readAgyModeFile)
			}
			limit := len(path) - 1
			if limit >= 4 && a.kind == "codex" && codexWrapper(path[limit-3:limit], p.image) {
				limit -= 3
			}
			for i := 1; i < limit; i++ {
				q := path[i]
				if q.image == p.image || q.name == "claude" || q.exeName == "claude" || q.codex() || q.agy() {
					who.Nested = true
					return who
				}
				if q.image == (image{}) {
					return agentwire.Attribution{}
				}
			}
			return who
		}
		pid = p.parent
	}
	return agentwire.Attribution{}
}

// segment is in peer-to-anchor order, immediately below the Codex anchor.
func codexWrapper(segment []process, exe image) bool {
	first, middle, last := segment[0], segment[1], segment[2]
	return first.name == "codex-linux-sandbox" && first.image == exe &&
		middle.name == "bwrap" && middle.exeName == "bwrap" && middle.image != (image{}) &&
		last.name == "codex-linux-sandbox" && last.image == exe
}
