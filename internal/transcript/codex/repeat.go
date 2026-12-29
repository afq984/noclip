package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// Repeated says whether another row tells more of the command that this one has.
// Codex writes a command that the model calls directly three times: as a
// function call, as an item with the command, its output and its exit code,
// and as the function's output, which reads as a success even where the user
// said no. The item stands for all three. One of a script, in code mode, is
// only an item. So it is with a tool that sends the user a message (Async),
// whose item is the message, if it's one that toUser shows.
//
// The item is looked for nearby, in the same turn, after a call and on both
// sides of an output, as a command in the background files some before it ends.
// Where it isn't found, the rows stay as they are.
func Repeated(ctx context.Context, r *jsonl.Reader, row jsonl.Row) (bool, error) {
	if row.TooLarge || !bytes.Contains(row.Data, []byte(`"function_call`)) {
		return false, nil
	}
	var v struct {
		Type    string
		Payload struct {
			Type, Name string
			Call       string `json:"call_id"`
			In         struct {
				Turn string `json:"turn_id"`
			} `json:"internal_chat_message_metadata_passthrough"`
		}
	}
	if json.Unmarshal(row.Data, &v) != nil || v.Type != "response_item" || v.Payload.Call == "" || v.Payload.In.Turn == "" {
		return false, nil
	}
	p := v.Payload
	switch {
	case p.Type == "function_call" && (p.Name == "exec_command" || strings.HasSuffix(p.Name, "_async")):
		return completed(ctx, r, row, true, p.In.Turn, p.Call)
	case p.Type == "function_call_output":
		before, err := completed(ctx, r, row, false, p.In.Turn, p.Call)
		if err != nil || before {
			return before, err
		}
		return completed(ctx, r, row, true, p.In.Turn, p.Call)
	}
	return false, nil
}

// completed looks for the item of a command or a message after row, or else before it, for 32
// rows or 1 MiB and no further than the turn.
func completed(ctx context.Context, r *jsonl.Reader, row jsonl.Row, after bool, turn, call string) (bool, error) {
	step, at := r.Prev, row.Off
	if after {
		step, at = r.Next, row.Next
	}
	for left, n := 1<<20, 0; left > 0 && n < 32; n++ {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		row, ok, err := step(at)
		if err != nil || !ok || row.TooLarge {
			return false, err
		}
		var v struct {
			Type    string
			Payload struct {
				Type string
				Turn string `json:"turn_id"`
				Item struct{ Type, ID string }
			}
		}
		if json.Unmarshal(row.Data, &v) == nil && v.Type == "event_msg" {
			p := v.Payload
			switch p.Type {
			case "task_started", "task_complete", "turn_aborted":
				return false, nil
			case "item_completed":
				if p.Turn == turn && p.Item.ID == call && p.Item.Type == "CommandExecution" {
					return true, nil
				}
				if p.Turn == turn && p.Item.ID == call && p.Item.Type == "AgentMessage" {
					all, err := t.Decode(row.Data)
					return err == nil && toUser(all.Get("payload", "item")) != nil, nil
				}
			}
		}
		left -= len(row.Data)
		at = row.Off
		if after {
			at = row.Next
		}
	}
	return false, nil
}
