// Package testtranscript generates synthetic transcripts without using user data.
package testtranscript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// LongTurn contains one prompt, 300 calls/results, long assistant text, and a
// row whose normally clipped bodies alone exceed a hub frame.
func LongTurn(agent string) []byte {
	var out bytes.Buffer
	row := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		out.Write(b)
		out.WriteByte('\n')
	}
	message := func(role, text string) {
		if agent == "claude" {
			if role == "user" {
				row(map[string]any{"type": role, "message": map[string]any{"content": text}})
			} else {
				row(map[string]any{"type": role, "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}})
			}
		} else {
			kind := "output_text"
			if role == "user" {
				kind = "input_text"
			}
			row(map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": role, "content": []any{map[string]any{"type": kind, "text": text}}}})
		}
	}
	message("user", "Run this synthetic coding session")
	for i := 0; i < 300; i++ {
		id := fmt.Sprintf("call-%03d", i)
		if agent == "claude" {
			row(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]string{"command": strings.Repeat("echo synthetic; ", 100)}}}}})
			row(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": strings.Repeat("synthetic result\n", 500)}}}})
		} else {
			row(map[string]any{"type": "response_item", "payload": map[string]any{"type": "function_call", "call_id": id, "name": "exec_command", "arguments": `{"cmd":"` + strings.Repeat("echo synthetic; ", 100) + `"}`}})
			row(map[string]any{"type": "response_item", "payload": map[string]any{"type": "function_call_output", "call_id": id, "output": strings.Repeat("synthetic result\n", 500)}})
		}
	}
	message("assistant", strings.Repeat("Long synthetic assistant text. <>&\x00α\n", 3000))
	if agent == "claude" {
		content := []any{}
		for i := 0; i < 12; i++ {
			content = append(content, map[string]any{"type": "text", "text": strings.Repeat("body <>&\x00α", 3000)})
		}
		row(map[string]any{"type": "assistant", "message": map[string]any{"content": content}})
	} else {
		// A diff's line count is clipped, but a single huge line is still huge.
		row(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "item_completed", "item": map[string]any{"type": "FileChange", "id": "pathological", "changes": map[string]any{"synthetic.go": map[string]string{"type": "update", "unified_diff": "@@ -0,0 +1,1 @@\n+" + strings.Repeat("<&>\x00", 12000)}}, "status": "completed"}}})
	}
	return out.Bytes()
}

// ClaudeChatTail places all chat slots in the last 2 MiB of a 60 MiB session.
func ClaudeChatTail(ids []string) []byte {
	var out bytes.Buffer
	out.Grow(61 << 20)
	result := fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"ordinary","content":%q}]}}`+"\n", strings.Repeat("ordinary tool output ", 220))
	fill := func(limit int) {
		for out.Len() < limit {
			if out.Len()%(1<<20) < len(result) {
				out.WriteString("{\"type\":\"system\",\"subtype\":\"compact_boundary\"}\n")
			}
			out.WriteString(result)
		}
	}
	fill(58 << 20)
	for i, id := range ids {
		fmt.Fprintf(&out, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"chat-%d","name":"Bash","input":{"command":"noclip msg send --to owner synthetic"}}]}}`+"\n", i)
		fmt.Fprintf(&out, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"chat-%d","content":"sent %s to the owner in thread thr_aaaaaaaaaaaaaaaa"}]}}`+"\n", i, id)
		fill((58 << 20) + (i+1)*(2<<20)/len(ids))
	}
	return out.Bytes()
}
