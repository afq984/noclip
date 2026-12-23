package claude

import (
	"fmt"
	"testing"
)

func TestActivityOf(t *testing.T) {
	said := func(typ, content, more string) Live {
		return Live{Type: typ, Frame: fmt.Appendf(nil, `{"type":%q,%s"message":{"id":"m","role":"assistant","content":[%s]}}`, typ, more, content)}
	}
	text := func(s string) string { return fmt.Sprintf(`{"type":"text","text":%q}`, s) }
	tool := func(name, input string) string {
		return fmt.Sprintf(`{"type":"tool_use","id":"t","name":%q,"input":%s}`, name, input)
	}
	for name, c := range map[string]struct {
		frame Live
		want  Activity
	}{
		"text":           {said("assistant", text("\n  ## Result\nmore"), ""), Activity{Reply: "## Result"}},
		"a file":         {said("assistant", tool("Edit", `{"file_path":"/w/p/docs/start.md"}`), ""), Activity{Step: "Edit docs/start.md"}},
		"a file outside": {said("assistant", tool("Read", `{"file_path":"/etc/hosts"}`), ""), Activity{Step: "Read /etc/hosts"}},
		"a command":      {said("assistant", tool("Bash", `{"command":"go test ./...\necho"}`), ""), Activity{Step: "go test ./..."}},
		"a search":       {said("assistant", tool("Grep", `{"pattern":"TODO"}`), ""), Activity{Step: "Grep TODO"}},
		"both":           {said("assistant", text("Now.")+","+tool("Bash", `{"command":"ls"}`), ""), Activity{Step: "ls", Reply: "Now."}},
		"a subagent's":   {said("assistant", text("inside"), `"parent_tool_use_id":"t",`), Activity{}},
		"the CLI's own":  {said("assistant", text("x"), `"isSynthetic":true,`), Activity{}},
		"a prompt":       {said("user", text("do it"), ""), Activity{}},
		"a piece":        {said("stream_event", "", ""), Activity{}},
		"the end":        {said("result", "", ""), Activity{Done: true}},
	} {
		if got := ActivityOf(c.frame, "/w/p"); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}
