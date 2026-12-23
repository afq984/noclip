package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/agentsock"
	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChatSlotsRequireTheAttributedProcess(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	const body = "A recorded reply"
	pid := os.Getpid()
	start := agentsock.ProcessStart(pid)
	if start == 0 {
		t.Fatal("test process has no kernel start time")
	}
	for _, tc := range []struct {
		name  string
		pid   int
		start uint64
		valid bool
	}{
		{"same process", pid, start, true},
		{"reused PID", pid, start + 1, false},
		{"exited process", 1 << 30, start, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, proc := t.TempDir(), t.TempDir()
			write := func(path, content string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(home, ".claude/sessions", fmt.Sprintf("%d.json", tc.pid)),
				fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":%d}`, tc.pid, id, tc.start))
			write(filepath.Join(proc, fmt.Sprint(tc.pid), "stat"),
				fmt.Sprintf("%d (claude) S %s%d 0\n", tc.pid, strings.Repeat("0 ", 18), tc.start))
			write(filepath.Join(home, ".claude/projects/test", id+".jsonl"),
				fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"text","text":%q}]}}`+"\n", body))
			resolver := conv.Resolver{Home: home, Proc: proc}
			s := server{transcripts: &resolver}
			who := agentwire.Attribution{Kind: "claude", AgentPID: tc.pid, AgentStart: tc.start}
			for call, slot := range map[string]*agentwire.LastText{
				"send": s.sendPosition(t.Context(), who),
				"stop": s.lastText(t.Context(), who, id, body),
			} {
				if (slot != nil) != tc.valid || slot != nil && (slot.Key != "claude/"+id || slot.Event == "") {
					t.Errorf("%s slot: %+v", call, slot)
				}
			}
		})
	}
}

func TestTranscriptStdioTempHOME(t *testing.T) {
	home := t.TempDir()
	sid := "11111111-1111-1111-1111-111111111111"
	key := "claude/" + sid
	path := filepath.Join(home, ".claude/projects/p", sid+".jsonl")
	os.MkdirAll(filepath.Dir(path), 0700)
	data := `{"type":"user","message":{"content":"hello"}}` + "\n" + `{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"` + strings.Repeat("reason ", 100) + `"}]}}` + "\n"
	os.WriteFile(path, []byte(data), 0600)
	bin := testherdr.RequireBinary(t, "NOCLIP_COORD_BIN")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--stdio", "--herdr-socket", filepath.Join(home, "absent.sock"))
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	in, e := cmd.StdinPipe()
	if e != nil {
		t.Fatal(e)
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	cmd.Stderr = os.Stderr
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { in.Close(); cmd.Process.Kill(); cmd.Wait() })
	enc := json.NewEncoder(in)
	dec := json.NewDecoder(out)
	request := func(id, method string, p any) proto.Frame {
		t.Helper()
		if e := enc.Encode(proto.Request{ID: id, Method: method, Params: proto.JSON(p)}); e != nil {
			t.Fatal(e)
		}
		var f proto.Frame
		if e := dec.Decode(&f); e != nil {
			t.Fatal(e)
		}
		if f.Error != nil {
			t.Fatal(f.Error)
		}
		return f
	}
	f := request("open", "transcript.open", map[string]any{"pane": map[string]string{"agent": "claude", "id": "fake"}, "agentSession": map[string]string{"agent": "claude", "kind": "id", "value": sid}})
	var opened conv.OpenReply
	if e = json.Unmarshal(f.Result, &opened); e != nil || opened.Stream == nil || opened.Stream.Key != key || opened.Liveness.State != "exited" {
		t.Fatal(opened, e)
	}
	f = request("read", "transcript.read", map[string]any{"key": key, "mode": "tail"})
	var page conv.Reply
	if e = json.Unmarshal(f.Result, &page); e != nil || len(page.Events) != 2 || page.Events[1].Thinking.More == nil {
		t.Fatal(page, e)
	}
	f = request("fetch", "transcript.fetch", map[string]any{"key": key, "handle": page.Events[1].Thinking.More.Handle, "offset": 2, "limit": 17})
	var fetch conv.FetchReply
	if e = json.Unmarshal(f.Result, &fetch); e != nil || len(fetch.Text) != 17 || fetch.Total != 700 {
		t.Fatal(fetch, e)
	}
	f = request("since", "transcript.read", map[string]any{"key": key, "mode": "since", "cursor": page.Cursor})
	var since conv.Reply
	if e = json.Unmarshal(f.Result, &since); e != nil || len(since.Events) != 0 || since.Reset != nil {
		t.Fatal(since, e)
	}
	f = request("before", "transcript.read", map[string]any{"key": key, "mode": "before", "before": transcript.Pos{KeyH: transcript.KeyHash(key), Gen: page.Stream.Gen, Off: page.Events[1].ID.Off}})
	var before conv.Reply
	if e = json.Unmarshal(f.Result, &before); e != nil || len(before.Events) != 1 {
		t.Fatal(before, e)
	}
	f = request("watch", "transcript.watch", map[string]any{"key": key, "cursor": page.Cursor})
	if f.Stream != "watch" || f.Seq != 1 {
		t.Fatal(f)
	}
	if e = enc.Encode(proto.Request{ID: "cancel", Method: "cancel", Params: proto.JSON(map[string]string{"id": "watch"})}); e != nil {
		t.Fatal(e)
	}
	done, ack := false, false
	for i := 0; i < 2; i++ {
		var f proto.Frame
		if e = dec.Decode(&f); e != nil {
			t.Fatal(e)
		}
		if f.Stream == "watch" && f.Done && f.Error == nil {
			done = true
		}
		if f.ID == "cancel" {
			ack = true
		}
	}
	if !done || !ack {
		t.Fatal("watch cancellation")
	}
	in.Close()
	if e = cmd.Wait(); e != nil {
		t.Fatal(e)
	}
}
func TestTranscriptRPCInvalid(t *testing.T) {
	s := server{transcripts: &conv.Resolver{Home: t.TempDir()}}
	for _, p := range []string{`{"key":"claude/../../etc/passwd","mode":"tail"}`, `{"key":"codex/nope","mode":"tail"}`} {
		if _, e := s.transcriptCall(context.Background(), "transcript.read", json.RawMessage(p)); e == nil {
			t.Fatal(p)
		}
	}
}

func TestTranscriptHerdrDiscoveryAdapter(t *testing.T) {
	home, e := os.MkdirTemp("/tmp", "hbtp-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(home)
	t.Setenv("HOME", home)
	pid := os.Getpid()
	b, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if e != nil {
		t.Fatal(e)
	}
	fields := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	start := fields[19]
	sid := "11111111-1111-1111-1111-111111111111"
	session := filepath.Join(home, ".claude/sessions", fmt.Sprint(pid)+".json")
	os.MkdirAll(filepath.Dir(session), 0700)
	os.WriteFile(session, []byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":%s,"status":"working"}`, pid, sid, start)), 0600)
	path := filepath.Join(home, ".claude/projects/p", sid+".jsonl")
	os.MkdirAll(filepath.Dir(path), 0700)
	os.WriteFile(path, []byte(`{"type":"user","message":{"content":"test prompt"}}`+"\n"), 0600)
	sock := filepath.Join(home, "fake.sock")
	listener, e := net.Listen("unix", sock)
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, e := listener.Accept()
			if e != nil {
				return
			}
			var req proto.Request
			if json.NewDecoder(c).Decode(&req) == nil {
				result := any(map[string]any{"type": "panes", "panes": []map[string]any{{"pane_id": "p", "agent": "claude"}}})
				if req.Method == "pane.process_info" {
					result = map[string]any{"type": "pane_process_info", "process_info": map[string]any{"pane_id": "p", "foreground_processes": []map[string]any{{"pid": pid, "name": "claude"}}}}
				}
				json.NewEncoder(c).Encode(proto.Frame{ID: req.ID, Result: proto.JSON(result)})
			}
			c.Close()
		}
	}()
	s := server{client: herdrsock.Client{Socket: sock}}
	result, e := s.transcriptCall(context.Background(), "transcript.open", proto.JSON(conv.OpenRequest{Pane: conv.Pane{ID: "p", Agent: "claude"}}))
	if e != nil {
		t.Fatal(e)
	}
	opened := result.(conv.OpenReply)
	if opened.Stream == nil || opened.Stream.Key != "claude/"+sid || opened.Liveness.State != "live" {
		t.Fatal(opened)
	}
	result, e = s.transcriptCall(context.Background(), "transcript.read", proto.JSON(map[string]string{"key": opened.Stream.Key, "mode": "tail"}))
	if e != nil {
		t.Fatal(e)
	}
	page := result.(conv.Reply)
	if page.Liveness.State != "live" || len(page.Events) != 1 {
		t.Fatal(page)
	}
	listener.Close()
	<-done
}
