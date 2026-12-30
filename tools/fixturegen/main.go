// fixturegen emits deterministic frontend fixtures from checked-in parser inputs.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"log"
	"os"
	"path/filepath"
	"strings"

	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
)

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
	return map[string]any{"m": "local", "key": key, "stream": map[string]any{"key": key, "gen": gen, "pv": parserVersion(key)}, "liveness": map[string]any{"state": "live"}, "events": events, "start": fmt.Sprintf("%08x:%s:0", t.KeyHash(key), gen), "cursor": t.Cursor{KeyH: t.KeyHash(key), Gen: gen, PV: parserVersion(key), Off: int64(len(raw)), Anchor: crc32.ChecksumIEEE(anchor)}.String(), "fromStart": true, "more": false}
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
	write("agents", map[string]any{"t": "agents.snapshot", "epoch": "e_fixture", "v": 1, "agents": []any{}})
	write("fetch", fetches)
	fmt.Printf("Generated %d Claude, %d Codex, %d long events.\n", len(ce), len(code), len(le))
}
