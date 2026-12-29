package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentsock"
	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/testbin"
	"github.com/afq984/noclip/internal/testherdr"
)

func TestStdioShutdownUnlinksAgentSocket(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "coord-stop-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			path := filepath.Join(dir, "agent.sock")
			herdrPath := filepath.Join(dir, "herdr.sock")
			herdr, err := net.ListenUnix("unix", &net.UnixAddr{Name: herdrPath, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer herdr.Close()
			cmd := exec.Command(testbin.RequireBinary(t, "NOCLIP_COORD_BIN"), "--stdio", "--herdr-socket", herdrPath)
			cmd.Env = []string{"HOME=" + dir, "XDG_RUNTIME_DIR=" + dir, "NOCLIP_AGENT_SOCK=" + path}
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				in.Close()
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() {
				exited <- cmd.Wait()
				close(exited)
			}()
			t.Cleanup(func() {
				_ = cmd.Process.Kill()
				<-exited
				in.Close()
			})
			requests := json.NewEncoder(in)
			if err := requests.Encode(proto.Request{ID: "socket", Method: "agentsock.serve"}); err != nil {
				t.Fatal(err)
			}
			testherdr.Wait(t, func() bool {
				conn, err := net.DialTimeout("unix", path, 50*time.Millisecond)
				if err != nil {
					return false
				}
				conn.Close()
				return true
			})
			if err := requests.Encode(proto.Request{ID: "in-flight", Method: "hello"}); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(time.Second)
			herdr.SetDeadline(deadline)
			blocked, err := herdr.AcceptUnix()
			if err != nil {
				t.Fatal(err)
			}
			defer blocked.Close()
			blocked.SetReadDeadline(deadline)
			var ping proto.Request
			if err := json.NewDecoder(blocked).Decode(&ping); err != nil || ping.Method != "ping" {
				t.Fatalf("in-flight herdr request = %v, error = %v", ping, err)
			}

			start := time.Now()
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			// Leave both stdin and the herdr request open during shutdown.
			select {
			case err := <-exited:
				if err != nil {
					t.Fatalf("coordinator exit: %v", err)
				}
			case <-time.After(100 * time.Millisecond):
				t.Fatal("coordinator did not exit within 100 ms of the signal")
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("socket survived shutdown: %v", err)
			}
			t.Logf("signal to exit and unlink: %s", time.Since(start))
		})
	}
}

func TestAgentSocketPeer(t *testing.T) {
	path := os.Getenv("NOCLIP_TEST_AGENT_PEER")
	if path == "" {
		return
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = json.NewEncoder(conn).Encode(agentwire.Request{ID: 1, Op: "hello", Params: proto.JSON(agentwire.Hello{Version: 1, Client: "hook"})}); err != nil {
		t.Fatal(err)
	}
	var frame agentwire.Frame
	if err = json.NewDecoder(conn).Decode(&frame); err != nil || frame.ID != 1 || string(frame.OK) != "{}" {
		t.Fatal(frame, err)
	}
}

func TestAgentSocketAttributionInPane(t *testing.T) {
	m := testherdr.New(t)
	t.Setenv("HOME", m.Home)
	t.Setenv("XDG_RUNTIME_DIR", m.Home+"/runtime_dir")
	path := agentwire.Socket()
	v := startServer(t, &server{client: m.Client, agentSocket: agentsock.New(m.Client)})
	v.request(t, "relay", "agentsock.serve", struct{}{})
	testherdr.Wait(t, func() bool { _, err := os.Stat(path); return err == nil })
	testherdr.Wait(t, func() bool {
		screen, _ := m.Client.PaneRead(context.Background(), m.Pane, "visible", 0)
		return strings.Contains(screen, "$")
	})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(m.Home, "go")
	peerCmd := "NOCLIP_TEST_AGENT_PEER=" + testherdr.Quote(path) + " " + testherdr.Quote(exe) + " -test.run '^TestAgentSocketPeer$'"
	agent := "while [ ! -f " + testherdr.Quote(ready) + " ]; do sleep .05; done; " + peerCmd + " & " + peerCmd + " & wait"
	if err = m.Client.SendText(t.Context(), m.Pane, "exec /bin/bash -c "+testherdr.Quote("exec -a claude /bin/bash -c "+testherdr.Quote(agent))); err != nil {
		t.Fatal(err)
	}
	if err = m.Client.SendKeys(t.Context(), m.Pane, []string{"Enter"}); err != nil {
		t.Fatal(err)
	}
	testherdr.Wait(t, func() bool {
		processes, _ := m.Client.ProcessInfo(t.Context(), m.Pane)
		for _, p := range processes {
			if len(p.Argv) > 0 && p.Argv[0] == "claude" {
				return true
			}
		}
		return false
	})
	m.Report(t, "claude", "working")
	v.request(t, "agents", "agents.watch", struct{}{})
	snapshot := v.until(t, func(f proto.Frame) bool { return f.Stream == "agents" })
	var agents coordapi.AgentsEvent
	if err := json.Unmarshal(snapshot.Data, &agents); err != nil || len(agents.Agents) != 1 ||
		agents.Agents[0].Process == nil || !agents.Agents[0].Process.Valid() {
		t.Fatalf("agent watch did not identify the process before a conversation: %+v, %v", agents, err)
	}
	process := *agents.Agents[0].Process
	v.request(t, "process", "agents.process", coordapi.TerminalParams{Terminal: m.Terminal})
	processReply := v.until(t, func(f proto.Frame) bool { return f.ID == "process" })
	var verified coordapi.AgentProcess
	if err := json.Unmarshal(processReply.Result, &verified); err != nil || verified != process {
		t.Fatalf("fresh lookup %+v did not match watcher %+v: %v", verified, process, err)
	}
	if err = os.WriteFile(ready, nil, 0600); err != nil {
		t.Fatal(err)
	}
	first := v.until(t, func(f proto.Frame) bool {
		return f.Stream == "relay" && strings.Contains(string(f.Data), `"type":"call"`)
	})
	second := v.until(t, func(f proto.Frame) bool {
		return f.Stream == "relay" && strings.Contains(string(f.Data), `"type":"call"`)
	})
	if first.Seq != 1 || second.Seq != 2 {
		t.Fatalf("stream sequences: %d, %d", first.Seq, second.Seq)
	}
	var prev uint64
	for _, frame := range []proto.Frame{first, second} {
		var event agentwire.Event
		if err = json.Unmarshal(frame.Data, &event); err != nil || event.Who.Term != m.Terminal || !event.Who.Direct || event.Who.Nested || event.Conn == prev {
			t.Fatal(event, err)
		}
		if event.Who.AgentPID != process.PID || event.Who.AgentStart != process.Start {
			t.Fatalf("hook process %+v differs from watcher %+v", event.Who, process)
		}
		prev = event.Conn
		rid := fmt.Sprintf("reply%d", frame.Seq)
		v.request(t, rid, "agentsock.reply", agentwire.Relay{Conn: event.Conn, Frame: agentwire.Frame{ID: event.ID, OK: proto.JSON(struct{}{})}})
		v.until(t, func(f proto.Frame) bool { return f.ID == rid })
	}
	v.request(t, "stop", "cancel", map[string]string{"id": "relay"})
	testherdr.Wait(t, func() bool { _, err := os.Stat(path); return os.IsNotExist(err) })
}
