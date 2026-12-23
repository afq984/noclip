package agentcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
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
				source := ""
				if input.Source == "compact" {
					source = " source=compact"
				}
				fmt.Fprintf(f, "%s %s ms=%d ppid=%d active=%t%s\n", event, outcome, time.Since(start).Milliseconds(), os.Getppid(), input.StopHookActive, source)
				f.Close()
			}
		}
	}()
	if len(args) < 2 || len(args) > 3 || args[0] != "claude" && args[0] != "codex" && args[0] != "agy" {
		return 0
	}
	kind := args[0]
	event = args[1]
	if os.Getenv("HERDR_PANE_ID") == "" {
		outcome = "outside_herdr"
		return 0
	}
	wake := len(args) == 3 && args[2] == "--wake" && kind == "claude" && (event == "SessionStart" || event == "Stop")
	if len(args) == 3 && !wake {
		return 0
	}
	budget := 2 * time.Second
	if kind == "agy" && event != "SessionStart" && event != "PreInvocation" && event != "Stop" {
		return 0
	}
	switch event {
	case "PreInvocation":
		if kind != "agy" {
			return 0
		}
		budget = 500 * time.Millisecond
	case "PostToolUse":
		budget = 500 * time.Millisecond
	case "PermissionRequest":
		budget = time.Second
	case "SessionStart":
		if !wake {
			budget = 4 * time.Second
		}
	case "Stop", "UserPromptSubmit":
	default:
		return 0
	}
	hookCtx, cancel := context.WithDeadline(ctx, start.Add(budget))
	defer cancel()
	data, err := readHookInput(hookCtx, t.in, maxInput+1)
	if err != nil || len(data) > maxInput {
		return 0
	}
	var payload struct {
		agentwire.HookInput
		ToolInput      json.RawMessage `json:"tool_input"`
		Cwd            string          `json:"cwd"`
		PermissionMode string          `json:"permission_mode"`
		AgentID        string          `json:"agent_id"`
	}
	if kind == "agy" {
		input.AgyHookInput, err = decodeAgyHook(event, data)
		if err != nil {
			return 0
		}
		if event == "PreInvocation" && *input.InvocationNum == 0 {
			// Leave time for the coordinator's delayed attribution retry at
			// turn start. Stdin still has the short PreInvocation deadline.
			cancel()
			hookCtx, cancel = context.WithDeadline(ctx, start.Add(2*time.Second))
			defer cancel()
		}
	} else {
		if json.Unmarshal(data, &payload) != nil || payload.SessionID == "" {
			return 0
		}
		input = payload.HookInput
		input.AgyHookInput = agentwire.AgyHookInput{}
		input.InputSHA = ""
		switch event {
		case "PostToolUse", "UserPromptSubmit":
			input = agentwire.HookInput{SessionID: input.SessionID, ToolName: input.ToolName}
			if event == "PostToolUse" && input.ToolName == "AskUserQuestion" {
				input.InputSHA = agentwire.AskHash(input.ToolName, payload.ToolInput)
			}
		default:
			input.ToolName = ""
		}
		if event == "Stop" && !wake {
			// Leave room for JSON escaping and retain more text than the hub's
			// final body limit so sanitizing still emits the truncation marker.
			input.LastAssistantMessage = agentwire.Clip(agentwire.CleanAutoBody(input.LastAssistantMessage), 24<<10)
		} else {
			input.LastAssistantMessage = ""
		}
	}
	if wake {
		params := agentwire.Wake{SessionID: input.SessionID, SessionStart: event == "SessionStart"}
		event += ".wake"
		return t.wake(ctx, params, &outcome)
	}

	hello := agentwire.Hello{Client: "hook", Version: 1}
	if kind == "codex" || kind == "agy" {
		hello.Version, hello.Agent = 2, kind
	}
	if event == "PermissionRequest" {
		t.approve(ctx, hookCtx, hello, agentwire.AskRequest{SessionID: payload.SessionID, TurnID: payload.TurnID, Cwd: payload.Cwd, PermissionMode: payload.PermissionMode, AgentID: payload.AgentID, ToolName: payload.ToolName, Raw: payload.ToolInput}, &outcome)
		return 0
	}
	var c *client
	switch event {
	case "SessionStart", "Stop", "UserPromptSubmit":
		c, err = connectRestartingHook(hookCtx, hello)
	default:
		c, err = connectAs(hookCtx, hello, 200*time.Millisecond, nil)
	}
	if err != nil {
		outcome = hookError(err)
		return 0
	}
	defer c.close()
	// Once the hook write starts, the hub may have acted even if we lose its reply.
	var result agentwire.HookResult
	if err = c.call("hook", agentwire.Hook{Event: event, Input: input}, &result); err != nil {
		outcome = hookError(err)
		return 0
	}
	if event == "SessionStart" && kind == "claude" {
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

func connectRestartingHook(ctx context.Context, hello agentwire.Hello) (*client, error) {
	const dialTimeout = 200 * time.Millisecond
	var c *client
	attempts := 0
	restarting := false
	started := time.Now()
	err := retryWhen(ctx, true, 75*time.Millisecond, 250*time.Millisecond, func(err error) bool {
		var refusal *agentwire.Refusal
		notReady := errors.As(err, &refusal) &&
			(refusal.Code == "not_an_agent" || refusal.Code == "hub_unreachable")
		if !retryable(err) && !notReady {
			return false
		}
		if restarting {
			return true
		}
		var socketPresent bool
		restarting, socketPresent = hookSocketActivity(started, notReady)
		if restarting {
			return true
		}
		// A crash can leave a stale socket without changing the directory.
		// Give it one short recovery probe, including when the state fallback
		// masked the runtime socket's ECONNREFUSED with ENOENT.
		return attempts == 1 && (errors.Is(err, syscall.ECONNREFUSED) ||
			errors.Is(err, syscall.ENOENT) && socketPresent ||
			errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.EOF) || errors.Is(err, syscall.EPIPE))
	}, func(attempt context.Context) error {
		if err := attempt.Err(); err != nil {
			return err
		}
		attempts++
		var err error
		c, err = connectAs(attempt, hello, dialTimeout, nil)
		return err
	})
	return c, err
}

func hookSocketActivity(started time.Time, reachedHello bool) (recent, socketPresent bool) {
	// A cold restart also waits for the agent snapshot. Allow for slower
	// startup on busy hosts while keeping long outages off this path.
	const recentWindow = 15 * time.Second
	oldest := started.Add(-recentWindow)
	for _, path := range agentwire.SocketCandidates() {
		info, err := os.Lstat(path)
		isSocket := err == nil && info.Mode()&os.ModeSocket != 0
		socketPresent = socketPresent || isSocket
		// A stale socket alone is not a restart signal. A hello refusal
		// shows the coordinator is answering on an existing socket.
		if !errors.Is(err, os.ErrNotExist) && !(reachedHello && isSocket) {
			continue
		}
		if dir, err := os.Stat(filepath.Dir(path)); err == nil {
			if modified := dir.ModTime(); !modified.Before(oldest) && !modified.After(time.Now()) {
				return true, socketPresent
			}
		}
	}
	return false, socketPresent
}

func decodeAgyHook(event string, data []byte) (agentwire.AgyHookInput, error) {
	var payload struct {
		agentwire.AgyHookInput
		LastUserInput string `json:"lastUserInput"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return agentwire.AgyHookInput{}, err
	}
	in := payload.AgyHookInput
	if !in.ValidFor(event) {
		return agentwire.AgyHookInput{}, errors.New("invalid Antigravity hook input")
	}
	in.Compact = event == "PreInvocation" && payload.LastUserInput == "/compact"
	return in, nil
}

func readHookInput(ctx context.Context, input io.Reader, limit int64) ([]byte, error) {
	if file, ok := input.(*os.File); ok {
		deadline, _ := ctx.Deadline()
		if file.SetReadDeadline(deadline) == nil {
			return io.ReadAll(io.LimitReader(input, limit))
		}
	}
	// A pipe inherited as stdin may not honor SetReadDeadline. The hook
	// process still exits at the deadline if the agent leaves it open.
	type read struct {
		data []byte
		err  error
	}
	result := make(chan read, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(input, limit))
		result <- read{data, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-result:
		return r.data, r.err
	}
}

func claudeWakeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, (claudeWakeTimeout-400)*time.Second)
}

func (t terminal) wake(ctx context.Context, params agentwire.Wake, outcome *string) int {
	ctx, cancel := claudeWakeContext(ctx)
	defer cancel()
	ctx, stop := whileAgentLives(ctx)
	defer stop()
	self := newWaiter()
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
				self.say()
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
		if retryable(err) {
			self.say()
		} else if !pendingWakeAttribution(err, params.SessionStart, connected, time.Now().Before(startupUntil)) {
			return 0
		}
		if !self.pause(ctx, 5*time.Second) {
			switch {
			case errors.Is(context.Cause(ctx), errAgentGone):
				*outcome = "agent_gone"
			case self.replaced():
				*outcome = "superseded"
			}
			return 0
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
