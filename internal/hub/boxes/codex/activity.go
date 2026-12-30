package codex

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// ActivityOf is the tool that l says the agent has begun to use, or that its turn is over. folder
// is as for Activity.Take. What the agent wrote comes with the turn's end (Output.Said).
func ActivityOf(l adapter.Live, folder string) (a adapter.Activity) {
	switch l.Type {
	case "turn/completed":
		a.Done = true
	case "item/started":
		var f struct{ Params struct{ Item startedItem } }
		if json.Unmarshal(l.Frame, &f) != nil {
			return a
		}
		if c := f.Params.Item.call(); c != nil {
			c.Label = transcript.Word(c.Name)
			a.Take(transcript.Event{Call: c}, folder)
		}
	}
	return a
}

// startedItem is a ThreadItem of app-server's, as far as a line of the list says it.
type startedItem struct {
	Type, Command, Path, Tool, Query, Prompt string
	CommandActions                           []struct{ Type, Path string }
	Changes                                  []struct{ Path string }
}

// call is the item as the session's file would have it, or nil for none of the agent's steps.
func (i startedItem) call() *transcript.ToolCall {
	switch i.Type {
	case "commandExecution":
		// Codex's word for it: a command that only reads is a read.
		if n := len(i.CommandActions); n > 0 && i.CommandActions[0].Path != "" &&
			!slices.ContainsFunc(i.CommandActions, func(a struct{ Type, Path string }) bool { return a.Type != "read" }) {
			return &transcript.ToolCall{Name: "read_file", Path: i.CommandActions[0].Path}
		}
		return &transcript.ToolCall{Name: "exec_command", Command: &transcript.Clip{Text: script(i.Command)}}
	case "fileChange":
		if len(i.Changes) > 0 {
			return &transcript.ToolCall{Name: "apply_patch", Path: i.Changes[0].Path}
		}
	case "webSearch":
		return &transcript.ToolCall{Name: "search_web", Title: transcript.OneLine(i.Query)}
	case "imageView":
		return &transcript.ToolCall{Name: "view_image", Path: i.Path}
	case "sleep":
		return &transcript.ToolCall{Name: "wait"}
	case "collabAgentToolCall":
		if i.Tool == "spawnAgent" {
			return &transcript.ToolCall{Name: "spawn_agent", Title: transcript.OneLine(i.Prompt)}
		}
	case "mcpToolCall", "dynamicToolCall":
		return &transcript.ToolCall{Name: i.Tool}
	}
	return nil
}

// script is what a shell was given to run, as in "bash -lc 'make test'", or else the whole command.
func script(command string) string {
	shell, rest, ok := strings.Cut(command, " -lc ")
	if !ok {
		shell, rest, ok = strings.Cut(command, " -c ")
	}
	if !ok || !strings.HasSuffix(shell, "sh") || strings.Contains(shell, " ") {
		return command
	}
	// One word of the shell's, which can be quoted in parts.
	var out strings.Builder
	var quote rune
	escaped := false
	for _, c := range rest {
		switch {
		case escaped:
			if quote == '"' && !strings.ContainsRune("\\\"$`", c) {
				out.WriteByte('\\')
			}
			out.WriteRune(c)
			escaped = false
		case c == '\\' && quote != '\'':
			escaped = true
		case c == quote:
			quote = 0
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
		case quote == 0 && c == ' ':
			return command
		default:
			out.WriteRune(c)
		}
	}
	if quote != 0 || escaped {
		return command
	}
	return out.String()
}

// Recent is the end of a thread's file.
func Recent(ctx context.Context, place ops.Place, thread string) ([]conv.Entry, error) {
	_, _, entries, _, err := (History{place: place, thread: thread}).Since(ctx)
	return entries, err
}

// Filed says whether a thread's file has something of it.
var Filed = ops.Func[string, bool]{Name: "codex.filed", Errors: fileErrors,
	Do: func(_ context.Context, home, thread string) (bool, error) {
		path, err := rows.FindSession(home, thread)
		if err != nil {
			return false, err
		}
		info, err := os.Stat(path)
		return err == nil && info.Mode().IsRegular() && info.Size() > 0, err
	}}
