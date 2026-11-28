package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/agentsock"
	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/testherdr"
)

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
