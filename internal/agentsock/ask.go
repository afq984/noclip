package agentsock

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/redact"
	"github.com/afq984/noclip/internal/transcript"
)

var (
	ErrApprovalAnswered   = errors.New("approval answered at the terminal")
	ErrApprovalUnverified = errors.New("terminal approval is not currently visible")
)

// AskObservation is local to one held connection.
type AskObservation struct {
	CallID        string
	Watch         func(context.Context) *agentwire.AskResult
	CheckDecision func(context.Context) error
}

type FindAskCall func(context.Context, agentwire.Attribution, agentwire.AskRequest, agentwire.AskOpen) AskObservation

func exactAsk(kind string, request agentwire.AskRequest) (agentwire.AskOpen, bool) {
	digest, err := hex.DecodeString(request.InputSHA)
	if err != nil || len(digest) != 32 || request.Event != "PermissionRequest" || request.SessionID == "" || len(request.SessionID) > 256 || request.ToolName == "" || len(request.ToolName) > 256 {
		return agentwire.AskOpen{}, false
	}
	open := agentwire.AskOpen{Event: request.Event, SessionID: request.SessionID, TurnID: request.TurnID, InputSHA: request.InputSHA}
	if len(request.Raw) > agentwire.MaxAskInput || bytes.Equal(request.Raw, []byte(`{"clipped":true}`)) {
		open.Clipped = true
		return open, true
	}
	if request.InputSHA != agentwire.AskHash(request.ToolName, request.Raw) {
		return open, false
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(request.Raw, &raw) != nil || raw == nil {
		open.Clipped = true
		return open, true
	}
	str := func(key string) string {
		var value string
		_ = json.Unmarshal(raw[key], &value)
		return value
	}
	input := map[string]any{}
	tool := request.ToolName
	open.Tool = agentwire.Tool{Name: display(tool), Kind: "other"}
	var targets []string
	switch tool {
	case "Bash":
		command := str("command")
		cwd := str("cwd")
		if cwd == "" {
			cwd = request.Cwd
		}
		input["command"], input["cwd"] = display(command), display(cwd)
		targets = []string{firstLine(display(command))}
		if kind == "codex" {
			open.Tool.Kind = "codex_exec"
			input["reason"] = display(str("reason"))
			if input["reason"] == "" {
				input["reason"] = display(str("description"))
			}
		} else {
			open.Tool.Kind = "bash"
			input["description"] = display(str("description"))
			// Only accept the expected scalars, never copy arbitrary JSON.
			var timeout int64
			var background bool
			_ = json.Unmarshal(raw["timeout"], &timeout)
			_ = json.Unmarshal(raw["run_in_background"], &background)
			input["timeoutMs"], input["background"] = timeout, background
		}
	case "Edit", "MultiEdit", "NotebookEdit":
		path := str("file_path")
		if tool == "NotebookEdit" {
			path = str("notebook_path")
		}
		targets = []string{path}
		input["path"] = display(path)
		if tool == "NotebookEdit" {
			open.Tool.Kind = "notebookedit"
			break
		}
		type edit struct {
			Old        string `json:"old_string"`
			New        string `json:"new_string"`
			ReplaceAll bool   `json:"replace_all"`
		}
		edits := []edit{{Old: str("old_string"), New: str("new_string")}}
		open.Tool.Kind = "edit"
		var replaceAll bool
		_ = json.Unmarshal(raw["replace_all"], &replaceAll)
		input["replaceAll"] = replaceAll
		if tool == "MultiEdit" {
			edits = nil
			_ = json.Unmarshal(raw["edits"], &edits)
			open.Tool.Kind = "multiedit"
			input["edits"] = len(edits)
		}
		diff := transcript.FileDiff{Path: display(path), Op: "modify"}
		for _, e := range edits {
			old, newText := lines(display(e.Old)), lines(display(e.New))
			hunk := transcript.Hunk{Old: [2]int{0, len(old)}, New: [2]int{0, len(newText)}}
			for _, line := range old {
				hunk.Lines = append(hunk.Lines, "-"+line)
			}
			for _, line := range newText {
				hunk.Lines = append(hunk.Lines, "+"+line)
			}
			diff.Removed += len(old)
			diff.Added += len(newText)
			diff.Hunks = append(diff.Hunks, hunk)
		}
		input["diff"] = diff
	case "Write":
		open.Tool.Kind = "write"
		path := str("file_path")
		targets = []string{path}
		local := path
		if !filepath.IsAbs(local) {
			local = filepath.Join(request.Cwd, local)
		}
		_, err := os.Lstat(local)
		input["exists"] = err == nil
		input["path"] = display(path)
		input["content"] = transcript.Clip{Text: display(str("content"))}
	case "WebFetch":
		open.Tool.Kind = "webfetch"
		rawURL := str("url")
		if parsed, err := url.Parse(rawURL); err == nil {
			targets = []string{parsed.Hostname()}
		}
		input["url"], input["prompt"] = display(fetchURL(rawURL)), display(str("prompt"))
	case "apply_patch":
		open.Tool.Kind = "codex_patch"
		patch := str("command")
		files := parsePatch(patch)
		if len(files) > 0 {
			path := files[0].Path
			if !filepath.IsAbs(path) && filepath.IsAbs(request.Cwd) {
				path = filepath.Join(request.Cwd, path)
			}
			targets = []string{path}
		}
		if len(files) == 0 {
			input["patch"] = display(patch)
		} else {
			input["files"] = files
		}
	case "AskUserQuestion":
		open.Tool.Kind = "question"
		if json.Unmarshal(raw["questions"], &open.Questions) != nil || len(open.Questions) == 0 {
			open.Clipped = true
			break
		}
		targets = []string{open.Questions[0].Question}
		for i := range open.Questions {
			q := &open.Questions[i]
			q.Header, q.Question = redact.Text(q.Header), redact.Text(q.Question)
			for j := range q.Options {
				o := &q.Options[j]
				o.Label, o.Description = redact.Text(o.Label), redact.Text(o.Description)
				o.Preview = clipBytes(redact.Text(o.Preview), 8<<10)
			}
		}
	default:
		if server, name, ok := strings.Cut(strings.TrimPrefix(tool, "mcp__"), "__"); strings.HasPrefix(tool, "mcp__") && ok {
			open.Tool.Kind = "mcp"
			targets = []string{server, name}
			input["server"], input["tool"] = display(server), display(name)
		}
	}
	if open.Tool.Kind == "mcp" || open.Tool.Kind == "other" || open.Tool.Kind == "notebookedit" {
		var pretty bytes.Buffer
		_ = json.Indent(&pretty, request.Raw, "", "  ")
		input["json"] = display(pretty.String())
	}
	for _, target := range targets {
		target = display(target)
		target = strings.TrimSpace(coordapi.Normalize(target))
		if target != "" {
			open.Targets = append(open.Targets, target)
		}
	}
	open.Input, _ = json.Marshal(input)
	return open, true
}

// fetchURL masks the authority's userinfo independently of URL validation:
// malformed escapes elsewhere in the URL must not expose credentials.
func fetchURL(raw string) string {
	start := 0
	if scheme := strings.Index(raw, "://"); scheme >= 0 {
		start = scheme + 3
	} else if strings.HasPrefix(raw, "//") {
		start = 2
	}
	authority := raw[start:]
	if end := strings.IndexAny(authority, "/?#"); end >= 0 {
		authority = authority[:end]
	}
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		return raw[:start] + "‹redacted›@" + raw[start+at+1:]
	}
	return raw
}

func display(text string) string {
	return agentwire.AskDisplay(redact.Text(text))
}

func clipBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	i := limit
	for i > 0 && s[i]&0xc0 == 0x80 {
		i--
	}
	return s[:i]
}

func lines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func firstLine(command string) string {
	for _, line := range strings.Split(agentwire.AskDisplay(command), "\n") {
		if line = strings.Join(strings.Fields(coordapi.Normalize(line)), " "); line != "" {
			return agentwire.Clip(line, 60)
		}
	}
	return ""
}

func parsePatch(patch string) []transcript.FileDiff {
	var files []transcript.FileDiff
	var file *transcript.FileDiff
	var hunk *transcript.Hunk
	rows := strings.Split(strings.TrimRight(display(patch), "\n"), "\n")
	if len(rows) < 3 || rows[0] != "*** Begin Patch" || rows[len(rows)-1] != "*** End Patch" {
		return nil
	}
	for _, line := range rows[1 : len(rows)-1] {
		switch {
		case strings.HasPrefix(line, "*** Add File: "), strings.HasPrefix(line, "*** Delete File: "), strings.HasPrefix(line, "*** Update File: "):
			action, path, _ := strings.Cut(strings.TrimPrefix(line, "*** "), " File: ")
			files = append(files, transcript.FileDiff{Path: path, Op: strings.ToLower(action)})
			file = &files[len(files)-1]
			if file.Op == "update" {
				file.Op = "modify"
			}
			hunk = nil
		case file == nil:
			return nil
		case strings.HasPrefix(line, "*** Move to: "):
			file.MoveTo = strings.TrimPrefix(line, "*** Move to: ")
			file.Op = "move"
		case strings.HasPrefix(line, "@@"):
			hunk = nil
		case strings.HasPrefix(line, "+"), strings.HasPrefix(line, "-"), strings.HasPrefix(line, " "):
			if hunk == nil {
				file.Hunks = append(file.Hunks, transcript.Hunk{})
				hunk = &file.Hunks[len(file.Hunks)-1]
			}
			hunk.Lines = append(hunk.Lines, line)
			if line[0] != '-' {
				hunk.New[1]++
			}
			if line[0] != '+' {
				hunk.Old[1]++
			}
			if line[0] == '+' {
				file.Added++
			}
			if line[0] == '-' {
				file.Removed++
			}
		case line == "*** End of File":
		default:
			return nil
		}
	}
	return files
}
