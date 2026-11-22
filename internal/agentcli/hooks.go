package agentcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
)

func (t terminal) hook(ctx context.Context, args []string) int {
	const maxInput = 1 << 20
	start := time.Now()
	outcome := "bad_input"
	event := "unknown"
	var input agentwire.HookInput
	defer func() {
		if path := os.Getenv("NOCLIP_HOOK_TRACE"); path != "" {
			f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
			if err == nil {
				fmt.Fprintf(f, "%s %s ms=%d ppid=%d active=%t\n", event, outcome, time.Since(start).Milliseconds(), os.Getppid(), input.StopHookActive)
				f.Close()
			}
		}
	}()
	if len(args) < 2 || len(args) > 3 || args[0] != "claude" || args[1] != "SessionStart" && args[1] != "Stop" {
		return 0
	}
	event = args[1]
	if os.Getenv("HERDR_PANE_ID") == "" {
		outcome = "outside_herdr"
		return 0
	}
	wake := len(args) == 3 && args[2] == "--wake"
	if len(args) == 3 && !wake {
		return 0
	}
	if input, ok := t.in.(*os.File); ok {
		_ = input.SetReadDeadline(start.Add(2 * time.Second))
	}
	data, err := io.ReadAll(io.LimitReader(t.in, maxInput+1))
	if err != nil || len(data) > maxInput || json.Unmarshal(data, &input) != nil || input.SessionID == "" {
		return 0
	}
	if event == "Stop" && !wake {
		// Leave room for JSON escaping and retain more text than the hub's
		// final body limit so sanitizing still emits the truncation marker.
		input.LastAssistantMessage = agentwire.Clip(agentwire.CleanAutoBody(input.LastAssistantMessage), 24<<10)
	} else {
		input.LastAssistantMessage = ""
	}
	if wake {
		params := agentwire.Wake{SessionID: input.SessionID, SessionStart: event == "SessionStart"}
		event += ".wake"
		return t.wake(ctx, params, &outcome)
	}

	ctx, cancel := context.WithDeadline(ctx, start.Add(2*time.Second))
	defer cancel()
	c, err := connect(ctx, "hook", 200*time.Millisecond)
	if err != nil {
		outcome = hookError(err)
		return 0
	}
	defer c.close()
	var result agentwire.HookResult
	if err = c.call("hook", agentwire.Hook{Event: event, Input: input}, &result); err != nil {
		outcome = hookError(err)
		return 0
	}
	if event == "SessionStart" {
		if env := os.Getenv("CLAUDE_ENV_FILE"); env != "" {
			f, err := os.OpenFile(env, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				outcome = "env_error"
				return 0
			}
			_, err = fmt.Fprintf(f, "export PATH=%s:\"$PATH\"\n", ShellQuote(filepath.Dir(t.launcher)))
			if closeErr := f.Close(); err != nil || closeErr != nil {
				outcome = "env_error"
				return 0
			}
		}
	}
	outcome = "ok"
	if result.Stdout != "" {
		if _, err = fmt.Fprintln(t.out, result.Stdout); err != nil {
			outcome = "output_error"
		} else {
			outcome = "output"
		}
	}
	return 0
}

func (t terminal) wake(ctx context.Context, params agentwire.Wake, outcome *string) int {
	ctx, cancel := context.WithTimeout(ctx, 86000*time.Second)
	defer cancel()
	startupUntil := time.Now().Add(15 * time.Second)
	connected := false
	for {
		helloCtx, stopHello := context.WithTimeout(ctx, 2*time.Second)
		c, err := connectHello(helloCtx, "wake", 200*time.Millisecond, nil)
		if err == nil {
			err = c.park(ctx)
			if err != nil {
				c.close()
			}
		}
		stopHello()
		if err == nil {
			connected = true
			err = c.request("doorbell.wait", params)
			var frame agentwire.Frame
			if err == nil {
				frame, err = c.receive()
			}
			c.close()
			if err == nil {
				*outcome = frame.Push
				if frame.Push == "ring" && frame.Text != "" {
					_, err = fmt.Fprintln(t.err, frame.Text)
					if err == nil {
						return 2
					}
				}
				return 0
			}
		}
		*outcome = hookError(err)
		if !retryable(err) && !pendingWakeAttribution(err, params.SessionStart, connected, time.Now().Before(startupUntil)) {
			return 0
		}
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0
		case <-timer.C:
		}
	}
}

// A startup wake may arrive just before herdr classifies the pane. Allow a
// short retry window, and still require a successful attributed hello.
func pendingWakeAttribution(err error, startup, connected, withinStartup bool) bool {
	var refusal *agentwire.Refusal
	return startup && !connected && withinStartup &&
		errors.As(err, &refusal) && refusal.Code == "not_an_agent"
}

func hookError(err error) string {
	var refusal *agentwire.Refusal
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	if retryable(err) {
		return "hub_unreachable"
	}
	return "error"
}
