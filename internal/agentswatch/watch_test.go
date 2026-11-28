package agentswatch

import (
	"context"
	"encoding/json"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/transcript/conv"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMetadataAppendRewriteAndStatus(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude/projects/p")
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, "session.jsonl")
	write := func(data string) {
		t.Helper()
		if e := os.WriteFile(path, []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	text := `{"type":"assistant","message":{"content":[{"type":"text","text":"answer"}]}}` + "\n"
	call := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"call1","name":"Bash","input":{"command":"echo hi"}}]}}` + "\n"
	write(text + call)
	s := Service{Resolver: conv.Resolver{Home: home}}
	v := &tracked{loc: conv.Located{Key: "claude/00000000-0000-4000-8000-000000000033", Path: path}, agent: coordapi.CAgent{Status: "working"}}
	s.metadata(context.Background(), v)
	if v.agent.Line2 == nil || v.agent.Line2.Src != "step" || v.callID != "call1" {
		t.Fatal(v.agent, v.callID)
	}
	// Status changes recompute presentation without resetting transcript state.
	v.agent.Status = "idle"
	s.metadata(context.Background(), v)
	if v.agent.Line2 == nil || v.agent.Line2.Text != "answer" || v.agent.Line2.Src != "text" {
		t.Fatal(v.agent)
	}
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if e != nil {
		t.Fatal(e)
	}
	f.WriteString(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"call1","content":"done"}]}}` + "\n")
	f.Close()
	s.metadata(context.Background(), v)
	if v.callID != "" {
		t.Fatal("completed call stayed pending", v.callID)
	}
	write(`{"type":"assistant","message":{"content":[{"type":"text","text":"rewritten"}]}}` + "\n")
	s.metadata(context.Background(), v)
	if v.agent.Line2 == nil || v.agent.Line2.Text != "rewritten" || v.callID != "" {
		t.Fatal(v.agent, v.callID)
	}
}

func TestUnreadableBlockedDialog(t *testing.T) {
	dir, e := os.MkdirTemp("/tmp", "aw")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	l, e := net.Listen("unix", dir+"/sock")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			var req proto.Request
			json.NewDecoder(c).Decode(&req)
			json.NewEncoder(c).Encode(proto.Frame{ID: req.ID, Error: &proto.Error{Code: "pane_not_found", Message: "gone"}})
			c.Close()
		}
	}()
	s := Service{Client: herdrsock.Client{Socket: dir + "/sock"}}
	v := &tracked{herdrStatus: "blocked", agent: coordapi.CAgent{Terminal: "t", Pane: "p", Agent: "claude"}}
	start := time.Now()
	s.readDialog(context.Background(), v, true)
	if v.agent.Dialog == nil || v.agent.Dialog.Parsed || v.agent.Dialog.Hash != "" || time.Since(start) > 1100*time.Millisecond {
		t.Fatal(v.agent.Dialog, time.Since(start))
	}
	l.Close()
	<-done
}
