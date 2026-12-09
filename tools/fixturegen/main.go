// fixturegen emits deterministic frontend fixtures from checked-in parser inputs.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/afq984/noclip/internal/hub"
	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
)

const now = 1794016800000
const gen = "0123456789abcdef"
const fixtureDir = "web/shared/fixtures"

var fetches = map[string]json.RawMessage{}

func retainMore(v any, full map[string]json.RawMessage) {
	switch x := v.(type) {
	case map[string]any:
		if h, ok := x["h"].(string); ok {
			if data, exists := full[h]; exists {
				fetches[h] = data
			}
		}
		for _, child := range x {
			retainMore(child, full)
		}
	case []any:
		for _, child := range x {
			retainMore(child, full)
		}
	}
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
func hash(v any) string {
	b, e := json.Marshal(v)
	must(e)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:16])
}
func encode(v any) []byte {
	b, e := json.MarshalIndent(v, "", "  ")
	must(e)
	return append(b, '\n')
}
func inputs(paths ...string) []byte {
	var b bytes.Buffer
	for _, p := range paths {
		v, e := os.ReadFile("internal/transcript/testdata/" + p)
		must(e)
		// Cases reuse the tool ID c1. Namespace it before parsing, including task links.
		if strings.Contains(p, "/claude/") {
			prefix := strings.TrimSuffix(filepath.Base(p), ".jsonl") + "-c1"
			v = []byte(strings.ReplaceAll(strings.ReplaceAll(string(v), `"c1"`, `"`+prefix+`"`), ">c1<", ">"+prefix+"<"))
		}
		b.Write(v)
		if len(v) > 0 && v[len(v)-1] != '\n' {
			b.WriteByte('\n')
		}
	}
	return b.Bytes()
}
func parse(raw []byte, parser t.Parser, key string) []t.Event {
	events := []t.Event{}
	off := int64(0)
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 4096), 16<<20)
	for sc.Scan() {
		row := sc.Bytes()
		v, e := t.Decode(row)
		must(e)
		t.Redact(v, t.Identity{})
		ev := parser(v, t.Context{Off: off})
		// Capture full fields before clipping, and retain only referenced handles.
		full := map[string]json.RawMessage{}
		for _, event := range ev {
			for _, field := range []string{"text", "command", "prompt", "summary", "diff"} {
				text, diff, ok := t.Field(event, field)
				if !ok {
					continue
				}
				value := map[string]any{"key": key, "text": text}
				if diff != nil {
					value = map[string]any{"key": key, "diff": diff}
				}
				data, e := json.Marshal(value)
				must(e)
				h := (t.Handle{Pos: t.Pos{KeyH: t.KeyHash(key), Gen: gen, Off: event.ID.Off}, N: event.ID.N, Field: field}).String()
				full[h] = data
			}
		}
		t.Trim(ev, key, gen)
		data, e := json.Marshal(ev)
		must(e)
		var wire any
		must(json.Unmarshal(data, &wire))
		retainMore(wire, full)
		events = append(events, ev...)
		off += int64(len(row) + 1)
	}
	must(sc.Err())
	return events
}
func parserVersion(key string) string {
	if strings.HasPrefix(key, "codex/") {
		return codex.Version
	}
	return claude.Version
}
func page(key string, raw []byte, events []t.Event) map[string]any {
	anchor := raw
	if len(anchor) > 64 {
		anchor = anchor[len(anchor)-64:]
	}
	return map[string]any{"m": "local", "key": key, "stream": map[string]any{"key": key, "gen": gen, "pv": parserVersion(key), "rv": "identity1"}, "liveness": map[string]any{"state": "live"}, "events": events, "start": fmt.Sprintf("%08x:%s:0", t.KeyHash(key), gen), "cursor": t.Cursor{KeyH: t.KeyHash(key), Gen: gen, PV: parserVersion(key), RV: "identity1", Off: int64(len(raw)), Anchor: crc32.ChecksumIEEE(anchor)}.String(), "fromStart": true, "more": false}
}
func ask(id, kind, title string, options []map[string]any) map[string]any {
	a := map[string]any{"id": id, "kind": kind, "parsed": true, "title": title, "subject": "go test ./auth/...", "question": title, "options": options, "footerKeys": []string{"Escape", "Tab"}, "openedAt": now - 180000, "asOf": now}
	a["hash"] = hash(a)
	a["exact"] = hash([]any{a, "pointer=1"})
	return a
}
func main() {
	workspace := os.Getenv("BUILD_WORKSPACE_DIRECTORY")
	if workspace == "" {
		log.Fatal("regenerate fixtures with bazel run //tools/fixturegen")
	}
	must(os.Chdir(workspace))
	must(os.MkdirAll(fixtureDir, 0755))
	generate(func(name string, v any) {
		must(os.WriteFile(filepath.Join(fixtureDir, name+".json"), encode(v), 0644))
	})
}

func generate(write func(string, any)) {
	raw := inputs("collie/claude/parse-basic.jsonl", "collie/claude/tools.jsonl", "collie/claude/subagent-async.jsonl", "collie/claude/parse-results.jsonl", "collie/claude/system-commands.jsonl", "collie/claude/parse-summary.jsonl", "collie/claude/images.jsonl")
	ce := parse(raw, claude.Parse, "claude/fixture")
	write("claude", page("claude/fixture", raw, ce))
	hostile := inputs("synthetic/claude/hostile.jsonl")
	write("hostile", page("claude/fixture", hostile, parse(hostile, claude.Parse, "claude/fixture")))
	codeRaw := inputs("synthetic/codex/code-mode.jsonl")
	code := parse(codeRaw, codex.Parse, "codex/fixture")
	write("codex", page("codex/fixture", codeRaw, code))
	// Repeat complete source rows, then parse once: positions and call IDs remain parser-derived.
	base := inputs("collie/claude/parse-basic.jsonl")
	var long bytes.Buffer
	perCopy := len(parse(base, claude.Parse, "claude/long"))
	for i := 0; i < (2000+perCopy-1)/perCopy; i++ {
		long.Write(base)
	}
	le := parse(long.Bytes(), claude.Parse, "claude/long")[:2000]
	write("long", page("claude/long", long.Bytes(), le))
	permission := ask("dlg_permission", "permission", "Allow Bash: go test ./auth/...", []map[string]any{{"n": "1", "key": "1", "label": "Yes", "role": "approve", "def": true}, {"n": "2", "key": "2", "label": "Yes, don't ask again", "role": "approve_always"}, {"n": "3", "key": "3", "label": "No, tell Claude why", "role": "deny_feedback"}})
	question := ask("dlg_question", "question", "Which site generator?", []map[string]any{{"n": "1", "key": "1", "label": "Astro", "role": "answer"}, {"n": "2", "key": "2", "label": "Hugo", "role": "answer"}, {"n": "3", "key": "3", "label": "Type an answer…", "role": "other", "needsText": true}})
	approval := ask("dlg_codex", "permission", "Approve command execution?", []map[string]any{{"n": "1", "key": "y", "label": "Approve once", "role": "approve"}, {"n": "2", "key": "p", "label": "Always approve", "role": "approve_always"}, {"n": "3", "key": "n", "label": "Reject", "role": "deny"}})
	approval["badge"] = hub.HarnessFor("codex").PermissionBadge(nil)
	write("asks", map[string]any{"permission": permission, "question": question, "codex": approval})
	machines := []map[string]any{{"m": "local", "label": "Local", "state": "up"}, {"m": "devbox", "label": "devbox", "state": "up"}, {"m": "sandbox-2", "label": "sandbox-2", "state": "down", "since": now - 120000, "error": "ssh: exit 255"}}
	agents := []map[string]any{}
	for i, s := range []string{"idle", "working", "blocked", "done", "unknown", "blocked", "blocked", "blocked", "working"} {
		m := "local"
		if i >= 2 {
			m = "devbox"
		}
		if i == 4 {
			m = "sandbox-2"
		}
		term := []string{"claude", "live", "permission", "codex", "unknown", "question", "approval", "worker", "worker-working"}[i]
		kind := "claude"
		key := "claude/fixture"
		if term == "codex" || term == "approval" {
			kind = "codex"
			key = "codex/fixture"
		}
		a := map[string]any{"m": m, "term": term, "kind": kind, "name": term, "status": s, "since": now - (i+1)*60000, "completionSeq": 1, "queued": 0, "stale": m == "sandbox-2", "asOf": now, "conv": map[string]any{"key": key, "liveness": "live"}, "line2": map[string]any{"text": "Fixture agent " + term, "src": "reply"}}
		harness := hub.HarnessFor(kind)
		a["harnessName"], a["capabilities"] = harness.Name, harness.Caps
		if s == "blocked" {
			x := permission
			if term == "question" {
				x = question
			}
			if term == "approval" {
				x = approval
			}
			a["ask"] = x
		}
		if i >= 7 {
			manager := "codex"
			if term == "worker-working" {
				manager = "worker"
			}
			a["managed"] = hub.Managed{By: &hub.AgentRef{M: m, Term: manager}}
		}
		agents = append(agents, a)
	}
	write("agents", map[string]any{"t": "agents.snapshot", "epoch": "e_fixture", "v": 1, "machines": machines, "agents": agents, "approvalDefaults": hub.ApprovalDefaults(nil)})
	screens := []any{}
	for i, a := range []map[string]any{permission, question, approval} {
		term := []string{"permission", "question", "approval"}[i]
		heading := []string{"╭─ Bash command ─╮", "╭─ Question ─╮", "╭─ Codex approval ─╮"}[i]
		lines := [][]any{{[]any{heading, 1}}, {[]any{a["subject"], 2}}, {[]any{a["question"], 0}}}
		for j, o := range a["options"].([]map[string]any) {
			prefix := "  "
			if j == 0 {
				prefix = "❯ "
			}
			lines = append(lines, []any{[]any{fmt.Sprintf("%s%s. %s", prefix, o["n"], o["label"]), 1}})
		}
		lines = append(lines, []any{[]any{"界", 2, 2}})
		screens = append(screens, map[string]any{"m": "devbox", "term": term, "rev": 1, "hash": hash(lines), "stable": hash(lines), "dialogExact": a["exact"], "scrolled": false, "asOf": now, "styles": []any{map[string]any{}, map[string]any{"fg": 2, "b": 1}, map[string]any{"fg": "#d7875f", "bg": 236, "r": 1}}, "lines": lines})
	}
	write("screens", screens)
	write("fetch", fetches)
	fmt.Printf("Generated %d Claude, %d Codex, %d long events (%s).\n", len(ce), len(code), len(le), strings.Join([]string{"agents", "asks", "screens"}, ", "))
}
