package conv

import (
	"os"
	"path/filepath"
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
func TestOpenAndSubagents(t *testing.T) {
	home := t.TempDir()
	r := Resolver{Home: home}
	parent := filepath.Join(home, ".claude/projects/p", sid+".jsonl")
	put(t, parent, "{}\n")
	req := OpenRequest{Key: "claude/" + sid}
	out := r.Open(req)
	if out.Path != parent || out.Liveness.Reason != "unwatched" {
		t.Fatal(out)
	}
	folder := filepath.Join(filepath.Dir(parent), sid, "subagents")
	put(t, filepath.Join(folder, "agent-a123abc.jsonl"), "{\"type\":\"user\",\"isSidechain\":true,\"message\":{\"content\":\"child\"}}\n")
	put(t, filepath.Join(folder, "agent-a123abc.meta.json"), `{"agentType":"Explore","description":"child","toolUseId":"call","parentAgentId":"a123def","spawnDepth":2}`)
	out = r.Open(OpenRequest{Parent: &Parent{Key: "claude/" + sid, ToolUseID: "call"}})
	if out.Key != "claude/"+sid+"/a123abc" || !out.Subagent {
		t.Fatal(out)
	}
	page, e := r.Service(out).Tail(Budget{})
	if e != nil || len(page.Events) != 1 || r.Service(out).agents()["call"].AgentID != "a123abc" {
		t.Fatal(page, e)
	}
	for _, req := range []OpenRequest{{Key: "claude/../bad"}, {Parent: &Parent{Key: "claude/" + sid + "/../../evil", ToolUseID: "call"}}} {
		if out := r.Open(req); out.Liveness.State != "stale" || out.Path != "" {
			t.Fatal(out)
		}
	}
	outside := filepath.Join(t.TempDir(), "other.jsonl")
	put(t, outside, "{}\n")
	os.Remove(filepath.Join(folder, "agent-a123abc.jsonl"))
	os.Symlink(outside, filepath.Join(folder, "agent-a123abc.jsonl"))
	if out := r.Open(OpenRequest{Parent: &Parent{Key: "claude/" + sid, ToolUseID: "call"}}); out.Path != "" {
		t.Fatal(out)
	}
}
func TestCodexKeyStaysExactAfterRewind(t *testing.T) {
	home := t.TempDir()
	r := Resolver{Home: home}
	folder := filepath.Join(home, ".codex/sessions/2026/11/02")
	put(t, filepath.Join(folder, "rollout-2026-11-02T10-00-00-"+sid+".jsonl"), "{}\n")
	put(t, filepath.Join(folder, "rollout-2026-11-02T11-00-00-"+sid+"_"+sid2+".jsonl"), "{}\n")
	exact := r.ByKey("codex/" + sid)
	if exact.Key != "codex/"+sid || exact.Path != filepath.Join(folder, "rollout-2026-11-02T10-00-00-"+sid+".jsonl") {
		t.Fatal(exact)
	}
}
