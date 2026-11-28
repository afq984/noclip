package conv

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sid = "11111111-1111-1111-1111-111111111111"
const sid2 = "22222222-2222-2222-2222-222222222222"

func put(t *testing.T, p, s string) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(s), 0600); e != nil {
		t.Fatal(e)
	}
}
func fixtureResolver(t *testing.T, agent string) (Resolver, string, string) {
	home := t.TempDir()
	proc := t.TempDir()
	r := Resolver{Home: home, Proc: proc, ProcessInfo: func(context.Context, string) ([]Process, error) { return []Process{{PID: 42, Name: agent}}, nil }}
	return r, home, proc
}
func session(t *testing.T, home, proc, id string, start int) {
	put(t, filepath.Join(home, ".claude/sessions/42.json"), fmt.Sprintf(`{"pid":42,"sessionId":%q,"procStart":%d,"status":"working"}`, id, start))
	put(t, filepath.Join(proc, "42/stat"), "42 (claude (odd) name) S "+strings.Repeat("0 ", 18)+"100 0\n")
}
func TestClaudePrimary(t *testing.T) {
	r, home, proc := fixtureResolver(t, "claude")
	session(t, home, proc, sid, 100)
	ctx := context.Background()
	out := r.Primary(ctx, Pane{Agent: "claude"})
	if out.Liveness.State != "pending" {
		t.Fatal(out)
	}
	put(t, filepath.Join(home, ".claude/projects/p", sid+".jsonl"), "{}\n")
	out = r.Primary(ctx, Pane{Agent: "claude"})
	if out.Liveness.State != "live" || out.Key != "claude/"+sid {
		t.Fatal(out)
	}
	session(t, home, proc, sid, 101)
	if out = r.Primary(ctx, Pane{Agent: "claude"}); out.Liveness.State != "none" {
		t.Fatal(out)
	}
	session(t, home, proc, "../bad", 100)
	if out = r.Primary(ctx, Pane{Agent: "claude"}); out.Liveness.State != "none" {
		t.Fatal(out)
	}
}

func TestPrimaryBindsConversationOnlyToStableProcess(t *testing.T) {
	r, home, proc := fixtureResolver(t, "claude")
	session(t, home, proc, sid, 100)
	r.ProcessStart = func(int) uint64 { return 100 }
	if out := r.Primary(t.Context(), Pane{Agent: "claude"}); out.PID != 42 || out.Start != 100 {
		t.Fatalf("stable process: %+v", out)
	}
	var start uint64 = 99
	r.ProcessStart = func(int) uint64 { start++; return start }
	if out := r.Primary(t.Context(), Pane{Agent: "claude"}); out.Key != "claude/"+sid || out.Start != 0 {
		t.Fatalf("process reused during observation: %+v", out)
	}
}
func TestCodexFDPrimary(t *testing.T) {
	r, home, proc := fixtureResolver(t, "codex")
	pane := Pane{Agent: "codex"}
	ctx := context.Background()
	if out := r.Primary(ctx, pane); out.Liveness.State != "pending" {
		t.Fatal(out)
	}
	os.MkdirAll(filepath.Join(proc, "42/fd"), 0700)
	for i, id := range []string{sid, sid2} {
		path := filepath.Join(home, ".codex/sessions/2026/11/02", fmt.Sprintf("rollout-2026-11-02T10-00-0%d-%s.jsonl", i, id))
		put(t, path, "{}\n")
		os.Symlink(path, filepath.Join(proc, "42/fd", fmt.Sprint(i)))
		out := r.Primary(ctx, pane)
		if out.Liveness.State != "live" || out.Key != "codex/"+id || out.CodexMode != "embedded" {
			t.Fatal(out)
		}
	}
	if out := r.Primary(ctx, Pane{Agent: "claude"}); out.Liveness.State != "stale" {
		t.Fatal(out)
	}
}
func TestPrimaryContainment(t *testing.T) {
	r, home, proc := fixtureResolver(t, "claude")
	session(t, home, proc, sid, 100)
	outside := filepath.Join(t.TempDir(), sid+".jsonl")
	put(t, outside, "{}\n")
	root := filepath.Join(home, ".claude/projects/p")
	os.MkdirAll(root, 0700)
	os.Symlink(outside, filepath.Join(root, sid+".jsonl"))
	if out := r.Primary(context.Background(), Pane{Agent: "claude"}); out.Liveness.State != "pending" || out.Path != "" {
		t.Fatal(out)
	}
}
func TestFallbackAndSubagents(t *testing.T) {
	r, home, _ := fixtureResolver(t, "sh")
	parent := filepath.Join(home, ".claude/projects/p", sid+".jsonl")
	put(t, parent, "{}\n")
	ctx := context.Background()
	for _, req := range []OpenRequest{{Pane: Pane{Agent: "claude"}, AgentSession: &Ref{Agent: "claude", Kind: "id", ID: sid}}, {Pane: Pane{Agent: "claude"}, Key: "claude/" + sid}} {
		out := r.Open(ctx, req)
		if out.Path != parent || out.Liveness.State != "exited" {
			t.Fatal(out)
		}
	}
	folder := filepath.Join(filepath.Dir(parent), sid, "subagents")
	put(t, filepath.Join(folder, "agent-a123abc.jsonl"), "{\"type\":\"user\",\"isSidechain\":true,\"message\":{\"content\":\"child\"}}\n")
	put(t, filepath.Join(folder, "agent-a123abc.meta.json"), `{"agentType":"Explore","description":"child","toolUseId":"call","parentAgentId":"a123def","spawnDepth":2}`)
	out := r.Open(ctx, OpenRequest{Pane: Pane{Agent: "claude"}, Parent: &Parent{Key: "claude/" + sid, ToolUseID: "call"}})
	if out.Key != "claude/"+sid+"/a123abc" || !out.Subagent {
		t.Fatal(out)
	}
	page, e := r.Service(out).Tail(Budget{})
	if e != nil || len(page.Events) != 1 || r.Service(out).agents()["call"].AgentID != "a123abc" {
		t.Fatal(page, e)
	}
	for _, req := range []OpenRequest{{Pane: Pane{Agent: "codex"}, AgentSession: &Ref{Agent: "claude", Kind: "id", ID: sid}}, {Pane: Pane{Agent: "claude"}, AgentSession: &Ref{Agent: "claude", Kind: "path", ID: parent}}, {Key: "claude/../bad"}, {Parent: &Parent{Key: "claude/" + sid + "/../../evil", ToolUseID: "call"}}} {
		if out := r.Open(ctx, req); out.Liveness.State != "stale" || out.Path != "" {
			t.Fatal(out)
		}
	}
	outside := filepath.Join(t.TempDir(), "other.jsonl")
	put(t, outside, "{}\n")
	os.Remove(filepath.Join(folder, "agent-a123abc.jsonl"))
	os.Symlink(outside, filepath.Join(folder, "agent-a123abc.jsonl"))
	if out := r.Open(ctx, OpenRequest{Parent: &Parent{Key: "claude/" + sid, ToolUseID: "call"}}); out.Path != "" {
		t.Fatal(out)
	}
}
func TestCodexDateFallback(t *testing.T) {
	r, home, _ := fixtureResolver(t, "sh")
	for _, day := range []string{"01", "02"} {
		for _, time := range []string{"10-00-00", "11-00-00"} {
			put(t, filepath.Join(home, ".codex/sessions/2026/11", day, "rollout-2026-11-"+day+"T"+time+"-"+sid+".jsonl"), "{}\n")
		}
	}
	out := r.Open(context.Background(), OpenRequest{Pane: Pane{Agent: "codex"}, AgentSession: &Ref{Agent: "codex", Kind: "id", ID: sid}})
	if out.Liveness.State != "exited" || !strings.Contains(out.Path, "02/rollout-2026-11-02T11-00-00") {
		t.Fatal(out)
	}
}
func TestCodexRefResolvesRewindButKeyStaysExact(t *testing.T) {
	r, home, _ := fixtureResolver(t, "sh")
	folder := filepath.Join(home, ".codex/sessions/2026/11/02")
	put(t, filepath.Join(folder, "rollout-2026-11-02T10-00-00-"+sid+".jsonl"), "{}\n")
	put(t, filepath.Join(folder, "rollout-2026-11-02T11-00-00-"+sid+"_"+sid2+".jsonl"), "{}\n")
	ref := r.Open(context.Background(), OpenRequest{Pane: Pane{Agent: "codex"}, AgentSession: &Ref{Agent: "codex", Kind: "id", Value: sid}})
	if ref.Key != "codex/"+sid+"_"+sid2 {
		t.Fatal(ref)
	}
	exact := r.ByKey("codex/" + sid)
	if exact.Key != "codex/"+sid || exact.Path == ref.Path {
		t.Fatal(exact)
	}
}
func TestUnknownProcessNameUsesPIDIdentity(t *testing.T) {
	r, home, proc := fixtureResolver(t, "node")
	session(t, home, proc, sid, 100)
	put(t, filepath.Join(home, ".claude/projects/p", sid+".jsonl"), "{}\n")
	out := r.Primary(context.Background(), Pane{Agent: "claude"})
	if out.Liveness.State != "live" || out.Key != "claude/"+sid {
		t.Fatal(out)
	}
}

func TestCodexModeUnknownWhenProcessInfoFails(t *testing.T) {
	r := Resolver{ProcessInfo: func(context.Context, string) ([]Process, error) {
		return nil, errors.New("process list unavailable")
	}}
	loc := r.Primary(t.Context(), Pane{ID: "pane", Agent: "codex"})
	if loc.CodexMode != "unknown" {
		t.Fatal(loc)
	}
}

func TestCodexModeRequiresEvidence(t *testing.T) {
	r, _, proc := fixtureResolver(t, "codex")
	put(t, filepath.Join(proc, "42/environ"), "")
	p := Process{PID: 42, Name: "codex", Argv: []string{"codex"}}
	r.ProcessInfo = func(context.Context, string) ([]Process, error) { return []Process{p}, nil }
	pane := Pane{Agent: "codex"}
	if loc := r.Primary(t.Context(), pane); loc.CodexMode != "unknown" {
		t.Fatal(loc)
	}
	p.Argv = append(p.Argv, "--no-daemon")
	if loc := r.Primary(t.Context(), pane); loc.CodexMode != "embedded" {
		t.Fatal(loc)
	}
}
