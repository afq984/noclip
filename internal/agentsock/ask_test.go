package agentsock

import (
	"encoding/json"
	"testing"

	"github.com/afq984/noclip/internal/agentwire"
)

func askFixture(t *testing.T, kind, tool string, fields map[string]string) (agentwire.AskOpen, map[string]json.RawMessage) {
	t.Helper()
	raw, _ := json.Marshal(fields)
	hash := agentwire.AskHash(tool, raw)
	open, ok := exactAsk(kind, agentwire.AskRequest{ToolName: tool, Raw: raw, InputSHA: hash, Event: "PermissionRequest", SessionID: "s"})
	var input map[string]json.RawMessage
	if !ok || open.InputSHA != hash || json.Unmarshal(open.Input, &input) != nil {
		t.Fatalf("tool %s: %+v", tool, open)
	}
	return open, input
}

func TestAskDisplayProjection(t *testing.T) {
	for _, tc := range []struct{ kind, tool, key, value, projected string }{
		{"claude", "Bash", "command", "printf one\rprintf two\u202e\x1b", "printf one\nprintf two\\u202e␛"},
		{"claude", "Write", "file_path", "report\u202egnp.sh\u0085", `report\u202egnp.sh\u0085`},
		{"codex", "apply_patch", "command", "*** Begin Patch\rjunk\u202e\r*** End Patch", "*** Begin Patch\njunk\\u202e\n*** End Patch"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			_, input := askFixture(t, tc.kind, tc.tool, map[string]string{tc.key: tc.value})
			key := tc.key
			switch tc.tool {
			case "Write":
				key = "path"
			case "apply_patch":
				key = "patch"
			}
			var got string
			if err := json.Unmarshal(input[key], &got); err != nil || got != tc.projected {
				t.Fatalf("projection: %q %v want %q", got, err, tc.projected)
			}
		})
	}
	if got := firstLine("\r\r\nprintf one\rprintf two"); got != "printf one" {
		t.Fatal(got)
	}
}

func TestWebFetchMasksUserinfoOnMalformedURLs(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"https://user:secret@host/%ZZ", "https://‹redacted›@host/%ZZ"},
		{"https://u%ZZ:p@host/ok", "https://‹redacted›@host/ok"},
		{"https://user:p@ss@host/path", "https://‹redacted›@host/path"},
		{"https://host/path@domain", "https://host/path@domain"},
	} {
		open, input := askFixture(t, "claude", "WebFetch", map[string]string{"url": tc.raw})
		var got string
		if err := json.Unmarshal(input["url"], &got); err != nil || got != tc.want {
			t.Fatalf("URL %q: %q %v", tc.raw, got, err)
		}
		if len(open.Targets) > 0 && open.Targets[0] != "host" {
			t.Fatalf("host target: %+v", open.Targets)
		}
	}
}
