package agentcli

import (
	"context"
	"encoding/json"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
)

func (t terminal) approve(ctx, opening context.Context, hello agentwire.Hello, request agentwire.AskRequest, outcome *string) {
	if request.ToolName == "" || len(request.Raw) == 0 {
		return
	}
	request.Event = "PermissionRequest"
	request.InputSHA = agentwire.AskHash(request.ToolName, request.Raw)
	if request.InputSHA == "" {
		return
	}
	raw := request.Raw
	if len(raw) > agentwire.MaxAskInput {
		request.Raw = json.RawMessage(`{"clipped":true}`)
	}
	c, err := connectAs(opening, hello, 200*time.Millisecond, nil)
	if err != nil {
		*outcome = hookError(err)
		return
	}
	defer c.close()
	var mode agentwire.AskMode
	if err := c.call("ask.open", request, &mode); err != nil {
		*outcome = hookError(err)
		return
	}
	*outcome = mode.Mode
	if mode.Mode != "hold" || c.park(ctx) != nil {
		return
	}
	for {
		c.conn.SetReadDeadline(time.Now().Add(15 * time.Second))
		frame, err := c.receive()
		if err != nil {
			*outcome = hookError(err)
			return
		}
		if frame.ID != 0 {
			return
		}
		switch frame.Push {
		case "keepalive":
			continue
		case "decide":
			if frame.Decision != nil && frame.Decision.InputSHA == request.InputSHA {
				decision := hookDecision(raw, request.ToolName, *frame.Decision)
				if decision != nil && json.NewEncoder(t.out).Encode(map[string]any{"hookSpecificOutput": map[string]any{
					"hookEventName": "PermissionRequest", "decision": decision,
				}}) == nil {
					*outcome = "output"
					c.conn.SetDeadline(time.Now().Add(5 * time.Second))
					_ = c.call("ask.ack", struct{}{}, nil)
				}
			}
		case "release":
			*outcome = "release"
		}
		return
	}
}

func hookDecision(raw json.RawMessage, tool string, d agentwire.Decision) map[string]any {
	decision := map[string]any{"behavior": d.Behavior}
	switch d.Behavior {
	case "deny":
		if tool == "AskUserQuestion" {
			return nil
		}
		if d.Message == "" {
			d.Message = "Denied by the owner from noclip."
		}
		decision["message"] = d.Message
	case "allow":
		if tool != "AskUserQuestion" {
			break
		}
		var input map[string]json.RawMessage
		var questions []agentwire.Question
		if json.Unmarshal(raw, &input) != nil || json.Unmarshal(input["questions"], &questions) != nil {
			return nil
		}
		answers, ok := agentwire.QuestionAnswers(questions, d.Answers)
		if !ok {
			return nil
		}
		input["answers"], _ = json.Marshal(answers)
		decision["updatedInput"] = input
	default:
		return nil
	}
	return decision
}
