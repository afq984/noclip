//go:build drift

package transcript_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var recordName = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

func names(s string) map[string]bool {
	out := map[string]bool{}
	for _, n := range strings.Fields(s) {
		out[n] = true
	}
	return out
}

// Allowlists are deliberately literal. New keys should appear in the report
// until reviewed; unknown key values are never read into diagnostics.
var claudeBase = "type uuid parentUuid timestamp sessionId cwd gitBranch version isSidechain isMeta userType slug agentId requestId permissionMode promptSource"
var claudeKeys = map[string]string{
	"user":                  "message toolUseResult sourceToolAssistantUUID isCompactSummary isVisibleInTranscriptOnly planContent imagePasteIds tool_use_result",
	"assistant":             "message thinkingDurationMs requestId error isApiErrorMessage model stopReason",
	"system":                "subtype content level durationMs compactMetadata logicalParentUuid",
	"attachment":            "attachment",
	"api-request":           "requestId request timestamp model messageCount requestSizeBytes",
	"api-request-blob":      "requestId request blob",
	"api-request-shape":     "requestId shape",
	"queue-operation":       "operation content delivery_id queueId",
	"file-history-snapshot": "snapshot messageId isSnapshotUpdate",
	"file-history-delta":    "delta messageId",
	"ai-title":              "aiTitle title",
	"last-prompt":           "lastPrompt prompt",
	"mode":                  "mode",
	"permission-mode":       "mode permissionMode",
	"atis-latch":            "atisLatch",
	"bridge-session":        "bridgeSessionId",
	"tools-used":            "tools",
	"session-owner":         "accountUuid organizationUuid",
}
var codexKeys = names("type timestamp payload metadata internal_chat_message_metadata_passthrough ordinal")
var resultKeys = names("stdout stderr interrupted isImage noOutputExpected returnCodeInterpretation persistedOutputPath persistedOutputSize persistedOutputFile persistedOutputType status isAsync agentId content filePath file_path path originalFile structuredPatch answers exitCode exit_code returnCode success durationMs backgroundTaskId taskId output prompt totalDurationMs totalTokens totalToolUseCount usage")

type driftSize struct {
	raw, wire int64
	buf       bytes.Buffer
	zip       *gzip.Writer
}

func TestDrift(test *testing.T) {
	if os.Getenv("NOCLIP_DRIFT_TEST") != "1" {
		test.Fatal("pass --test_env=NOCLIP_DRIFT_TEST=1 to audit transcripts")
	}
	home := os.Getenv("DRIFT_HOME")
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			test.Fatal(err)
		}
	}
	roots := []string{filepath.Join(home, ".claude/projects"), filepath.Join(home, ".codex/sessions")}
	roots = append(roots, filepath.SplitList(os.Getenv("DRIFT_ROOTS"))...)
	if unknown := auditDrift(test, roots, test.Logf); os.Getenv("DRIFT_STRICT") == "1" && unknown {
		test.Fatal("unknown record types or names detected (counts above)")
	}
}

func auditDrift(test *testing.T, roots []string, logf func(string, ...any)) bool {
	test.Helper()
	counts := map[string]int{}
	sizes := map[string]*driftSize{}
	files, rows, bad, large, oversize, unknown := 0, 0, 0, 0, 0, 0
	unknownNames := 0
	seen := map[string]bool{}
	add := func(category, name string) {
		if !recordName.MatchString(name) {
			unknownNames++
			return
		}
		counts[category+" "+name]++
	}
	var blocks func(*t.Value)
	blocks = func(v *t.Value) {
		if v == nil {
			return
		}
		if role := v.Get("role").String(); role != "" {
			add("role", role)
		}
		if v.IsArray {
			for _, b := range v.List() {
				if typ := b.Get("type").String(); typ != "" {
					add("block", typ)
				}
				blocks(b)
			}
		} else {
			for _, p := range v.Pairs() {
				switch p.Key {
				case "content", "message", "summary":
					blocks(p.Value)
				}
			}
		}
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		filepath.WalkDir(root, func(path string, d os.DirEntry, e error) error {
			if e != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
				return nil
			}
			real, e := jsonl.Contained(root, path)
			if e != nil || seen[real] {
				return nil
			}
			seen[real] = true
			r, e := jsonl.Open(real)
			if e != nil {
				return nil
			}
			defer r.Close()
			files++
			isCodex := strings.HasPrefix(filepath.Base(path), "rollout-") || strings.Contains(path, "/codex/")
			group := "claude-main"
			if strings.Contains(path, "/subagents/") {
				group = "claude-subagent"
			}
			if isCodex {
				group = "codex"
			}
			size := sizes[group]
			if size == nil {
				size = &driftSize{}
				size.zip = gzip.NewWriter(&size.buf)
				sizes[group] = size
			}
			for off := int64(0); ; {
				row, ok, e := r.Next(off)
				if e != nil || !ok {
					break
				}
				off = row.Next
				rows++
				size.raw += row.Next - row.Off
				if row.Next-row.Off > 64<<10 {
					large++
				}
				if row.TooLarge {
					oversize++
					continue
				}
				v, e := t.Decode(row.Data)
				if e != nil {
					bad++
					continue
				}
				t.Redact(v, nil)
				typ := v.Get("type").String()
				agent := "claude"
				parse := claude.Parse
				if isCodex {
					agent = "codex"
					parse = codex.Parse
				}
				add(agent+".row", typ)
				blocks(v)
				p := v.Get("payload")
				if isCodex {
					switch typ {
					case "session_meta":
						for _, key := range []string{"history_mode", "cli_version"} {
							if p.Has(key) {
								add("codex."+key, p.Get(key).String())
							}
						}
					case "event_msg":
						add("codex.event_msg", p.Get("type").String())
						item := p.Get("item")
						if item != nil {
							add("codex.item", item.Get("type").String())
							if item.Has("status") {
								add("codex.status", item.Get("status").String())
							}
							for _, cmd := range item.Get("parsed_cmd").List() {
								add("codex.parsed_cmd", cmd.Get("type").String())
							}
							for _, change := range item.Get("changes").Pairs() {
								add("codex.change", change.Value.Get("type").String())
							}
						}
					case "response_item":
						add("codex.response_item", p.Get("type").String())
						if p.Get("type").String() == "custom_tool_call" {
							add("codex.custom_tool_call", p.Get("name").String())
						}
						blocks(p)
					}
					for _, pair := range v.Pairs() {
						if !codexKeys[pair.Key] {
							add("codex.extra-key", pair.Key)
						}
					}
				} else {
					if typ == "system" {
						add("claude.system", v.Get("subtype").String())
					}
					if typ == "attachment" {
						add("claude.attachment", v.Get("attachment", "type").String())
					}
					allow := names(claudeBase + " " + claudeKeys[typ])
					category := "claude.extra-key"
					if recordName.MatchString(typ) {
						category += "." + typ
					}
					for _, pair := range v.Pairs() {
						if !allow[pair.Key] {
							add(category, pair.Key)
						}
					}
					for _, pair := range v.Get("toolUseResult").Pairs() {
						if !resultKeys[pair.Key] {
							add("claude.toolUseResult.extra-key", pair.Key)
						}
					}
				}
				events := parse(v, t.Context{Off: row.Off, Subagent: group == "claude-subagent"})
				t.Trim(events, "drift", r.Gen)
				for _, ev := range events {
					if ev.Unknown != nil {
						unknown++
						add("unknown", ev.Unknown.Type)
					}
					if ev.Call != nil && ev.Call.Tool == "other" {
						add("tool.other", ev.Call.Name)
					}
					b, e := json.Marshal(ev)
					if e != nil {
						test.Fatal("event encoding failed")
					}
					b = append(b, '\n')
					size.wire += int64(len(b))
					size.zip.Write(b)
				}
			}
			return nil
		})
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	logf("files=%d rows=%d bad=%d over64KiB=%d overMaxRow=%d unknown=%d unknownNames=%d", files, rows, bad, large, oversize, unknown, unknownNames)
	for _, k := range keys {
		logf("%s count=%d", k, counts[k])
	}
	groups := []string{"claude-main", "claude-subagent", "codex"}
	for _, group := range groups {
		if size := sizes[group]; size != nil {
			size.zip.Close()
			logf("size %s raw=%d trimmed=%d gzip=%d trimmedPct=%.2f gzipPct=%.2f", group, size.raw, size.wire, size.buf.Len(), 100*float64(size.wire)/float64(size.raw), 100*float64(size.buf.Len())/float64(size.raw))
		}
	}
	return unknown > 0 || unknownNames > 0
}

func TestDriftPolicy(test *testing.T) {
	root := test.TempDir()
	for file, body := range map[string]string{
		"claude.jsonl": `{"type":"user","message":{"role":"user","content":"[Private Label] synthetic prompt"},"private extra":"unused","extra_name":"unused"}
{"type":"user","message":{"role":"user","content":"[PrivateIdentifier] synthetic prompt"}}
{"type":"private record","valid_key":"unused"}
`,
		"rollout-codex.jsonl": `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<PrivateIdentifier> synthetic prompt"}]}}
{"type":"response_item","payload":{"type":"custom_tool_call","name":"private tool"}}
`,
	} {
		if err := os.WriteFile(filepath.Join(root, file), []byte(body), 0600); err != nil {
			test.Fatal(err)
		}
	}
	var output strings.Builder
	unknown := auditDrift(test, []string{root}, func(format string, args ...any) {
		fmt.Fprintf(&output, format+"\n", args...)
	})
	if !unknown || strings.Contains(output.String(), "unknownNames=0") {
		test.Fatalf("invalid record names were not counted: %s", output.String())
	}
	if !strings.Contains(output.String(), "claude.extra-key.user extra_name count=1") {
		test.Fatalf("valid record name was not counted: %s", output.String())
	}
	for _, value := range []string{"Private Label", "PrivateIdentifier", "private extra", "private record", "private tool", "synthetic prompt"} {
		if strings.Contains(output.String(), value) {
			test.Errorf("audit leaked %q", value)
		}
	}
}
