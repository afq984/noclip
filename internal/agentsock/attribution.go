package agentsock

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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
	name        string
}

func readProcess(pid int) (process, error) {
	dir := "/proc/" + strconv.Itoa(pid)
	stat, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return process{}, err
	}
	return parseProcess(pid, dir, string(stat))
}

func parseProcess(pid int, dir, stat string) (process, error) {
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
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
	var exe syscall.Stat_t
	if err = syscall.Stat(dir+"/exe", &exe); err != nil {
		return process{}, err
	}
	line, err := os.ReadFile(dir + "/cmdline")
	if err != nil {
		return process{}, err
	}
	argv0, _, _ := strings.Cut(string(line), "\x00")
	return process{pid: pid, parent: ppid, start: start, image: image{uint64(exe.Dev), exe.Ino}, name: filepath.Base(argv0)}, nil
}

type anchor struct {
	process           process
	term, label, name string
}

type anchorSource interface {
	AgentList(context.Context) ([]herdrsock.AgentInfo, error)
	PaneList(context.Context) ([]herdrsock.PaneInfo, error)
	ProcessInfo(context.Context, string) ([]herdrsock.Process, error)
}

type processKey struct {
	pid   int
	start uint64
}

type attribution struct {
	client     anchorSource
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
		if agent.Agent != "claude" {
			continue
		}
		procs, err := a.client.ProcessInfo(ctx, agent.Pane)
		if err != nil {
			return nil, err
		}
		var oldest process
		for _, p := range procs {
			if len(p.Argv) > 0 && filepath.Base(p.Argv[0]) != "claude" || len(p.Argv) == 0 && p.Name != "claude" {
				continue
			}
			current, err := readProcess(p.PID)
			if err != nil {
				return nil, err
			}
			if current.name == "claude" && (oldest.pid == 0 || current.start < oldest.start || current.start == oldest.start && current.pid < oldest.pid) {
				oldest = current
			}
		}
		if oldest.pid != 0 {
			anchors[oldest.pid] = anchor{process: oldest, term: agent.Terminal, label: labels[agent.Pane], name: redact.Text(agent.Name)}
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
	if who.Term != "" {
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
	if fresh && who.Term == "" {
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
		path = append(path, p)
		if a, ok := anchors[pid]; ok && a.process.start == p.start && a.process.image == p.image {
			for _, step := range path {
				check, err := read(step.pid)
				if err != nil || check.start != step.start {
					return agentwire.Attribution{}
				}
			}
			if exited() {
				return agentwire.Attribution{}
			}
			who := agentwire.Attribution{Term: a.term, Label: a.label, AgentName: a.name, AgentPID: p.pid, AgentStart: p.start, Direct: len(path) == 2}
			for i := 1; i < len(path)-1; i++ {
				q := path[i]
				who.Nested = who.Nested || q.image == p.image || q.name == "claude" || q.name == "codex"
			}
			return who
		}
		pid = p.parent
	}
	return agentwire.Attribution{}
}
