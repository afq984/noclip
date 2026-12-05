package coordapi

import (
	"encoding/json"
	"strings"

	"github.com/afq984/noclip/internal/agentwire"
)

// MatchesToolApproval correlates the screen's tool subject with the hook input.
// The caller checks process identity and the session before using the match.
func MatchesToolApproval(content *ApprovalMatch, open agentwire.AskOpen) bool {
	if content == nil || len(content.Lines) == 0 {
		return false
	}
	switch content.Family {
	case "bash", "codex_exec":
		var input struct{ Command string }
		return open.Tool.Kind == content.Family && json.Unmarshal(open.Input, &input) == nil && commandMatches(content, input.Command)
	case "file", "codex_patch":
		switch open.Tool.Kind {
		case "edit", "multiedit", "write", "notebookedit":
			if content.Family != "file" {
				return false
			}
		case "codex_patch":
			if content.Family != "codex_patch" {
				return false
			}
		default:
			return false
		}
		if len(content.Lines) != 1 || len(open.Targets) != 1 {
			return false
		}
		path, target := agentwire.AskDisplay(content.Lines[0]), open.Targets[0]
		return path != "" && (path == target || !strings.HasPrefix(path, "/") && strings.HasSuffix(target, "/"+path))
	case "webfetch":
		return open.Tool.Kind == "webfetch" && len(open.Targets) == 1 && len(content.Lines) == 1 && strings.EqualFold(content.Lines[0], open.Targets[0])
	case "mcp":
		if open.Tool.Kind != "mcp" || len(open.Targets) != 2 || len(content.Lines) != 2 {
			return false
		}
		return strings.EqualFold(content.Lines[0], open.Targets[0]) &&
			strings.EqualFold(content.Lines[1], strings.ReplaceAll(open.Targets[1], "_", " "))
	}
	return false
}

func commandMatches(content *ApprovalMatch, command string) bool {
	shown := content.Lines
	lines := strings.Split(strings.TrimSuffix(command, "\n"), "\n")
	if len(shown) > len(lines) {
		return false
	}
	for i, line := range shown {
		got := strings.TrimSpace(Normalize(agentwire.AskDisplay(line)))
		want := strings.TrimSpace(Normalize(lines[i]))
		if got == want {
			continue
		}
		prefix, cut := strings.CutSuffix(got, "…")
		if !content.Truncated || !cut || prefix == "" || !strings.HasPrefix(want, prefix) {
			return false
		}
		if i == len(shown)-1 {
			return true
		}
	}
	return len(shown) == len(lines) || content.Truncated
}
