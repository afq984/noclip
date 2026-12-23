package agentcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
)

func socketFixture(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "agent-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "socket")
	t.Setenv("NOCLIP_AGENT_SOCK", path)
	return path
}

func fakePeer(t *testing.T, path string, handler func(int, *json.Decoder, *json.Encoder)) net.Listener {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			handler(i, json.NewDecoder(bufio.NewReader(conn)), json.NewEncoder(conn))
			conn.Close()
		}
	}()
	t.Cleanup(func() { l.Close(); <-done })
	return l
}

func peerHello(dec *json.Decoder, enc *json.Encoder) bool {
	var req agentwire.Request
	return dec.Decode(&req) == nil && req.Op == "hello" &&
		enc.Encode(agentwire.Frame{ID: req.ID, OK: json.RawMessage(`{}`)}) == nil
}

func runFixtureHook(ctx context.Context, kind, event string) string {
	var out bytes.Buffer
	Run(ctx, []string{"hook", kind, event}, strings.NewReader(`{"session_id":"session","last_assistant_message":"completed turn"}`), &out, io.Discard)
	return out.String()
}

func staleHookSocket(t *testing.T, path string) {
	t.Helper()
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	socket.SetUnlinkOnClose(false)
	if err := socket.Close(); err != nil {
		t.Fatal(err)
	}
}

func hookFixtureReply(dec *json.Decoder, enc *json.Encoder, event, output string) {
	var req agentwire.Request
	var hook agentwire.Hook
	if dec.Decode(&req) != nil || req.Op != "hook" || json.Unmarshal(req.Params, &hook) != nil || hook.Event != event ||
		(event == "Stop" && hook.Input.LastAssistantMessage != "completed turn") {
		return
	}
	body, _ := json.Marshal(agentwire.HookResult{Stdout: output})
	_ = enc.Encode(agentwire.Frame{ID: req.ID, OK: body})
}

func TestHookRetriesAbsentThenRefusedSocket(t *testing.T) {
	for _, tc := range []struct{ kind, event, output string }{
		{"claude", "SessionStart", "Introduction and pending messages"},
		{"codex", "Stop", "Pending messages after Stop"},
		{"claude", "UserPromptSubmit", "Delivery point recorded"},
	} {
		t.Run(tc.event, func(t *testing.T) {
			t.Setenv("HERDR_PANE_ID", "pane")
			path := socketFixture(t)
			done := make(chan string, 1)
			go func() { done <- runFixtureHook(t.Context(), tc.kind, tc.event) }()
			time.Sleep(40 * time.Millisecond)
			staleHookSocket(t, path)
			time.Sleep(140 * time.Millisecond)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			fakePeer(t, path, func(_ int, dec *json.Decoder, enc *json.Encoder) {
				if peerHello(dec, enc) {
					hookFixtureReply(dec, enc, tc.event, tc.output)
				}
			})
			if got := <-done; got != tc.output+"\n" {
				t.Fatalf("hook output = %q, want %q", got, tc.output)
			}
		})
	}
}

func TestHookRetriesOnlyTemporaryHelloRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		followup   bool
	}{
		{"not ready", "not_an_agent", true},
		{"hub starting", "hub_unreachable", true},
		{"never attributed", "not_an_agent", false},
		{"sandbox", "sandbox_blocked", false},
		{"nested", "nested_agent", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HERDR_PANE_ID", "pane")
			var attempts atomic.Int32
			fakePeer(t, socketFixture(t), func(i int, dec *json.Decoder, enc *json.Encoder) {
				attempts.Add(1)
				if i > 0 && tc.followup {
					if peerHello(dec, enc) {
						hookFixtureReply(dec, enc, "Stop", "delivered")
					}
					return
				}
				var req agentwire.Request
				if dec.Decode(&req) == nil {
					_ = enc.Encode(agentwire.Frame{ID: req.ID, Err: agentwire.Refuse(tc.code)})
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 265*time.Millisecond)
			defer cancel()
			start := time.Now()
			got := runFixtureHook(ctx, "codex", "Stop")
			count, elapsed := attempts.Load(), time.Since(start)
			switch {
			case tc.followup:
				if got != "delivered\n" || count != 2 {
					t.Fatalf("output=%q attempts=%d", got, count)
				}
			case tc.code == "not_an_agent":
				if got != "" || count < 2 || elapsed < 240*time.Millisecond || elapsed > 360*time.Millisecond {
					t.Fatalf("persistent refusal: output=%q attempts=%d elapsed=%v", got, count, elapsed)
				}
			default:
				if got != "" || count != 1 {
					t.Fatalf("permanent refusal: output=%q attempts=%d", got, count)
				}
			}
		})
	}
}

func TestHookStaleSocketRecoveryAndFastFailure(t *testing.T) {
	t.Setenv("HERDR_PANE_ID", "pane")
	root := filepath.Dir(socketFixture(t))
	t.Setenv("NOCLIP_AGENT_SOCK", "")
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "runtime"))
	t.Setenv("XDG_STATE_HOME", root)
	path := agentwire.Socket()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ageDirectory := func() {
		old := time.Now().Add(-10 * time.Minute)
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
	}
	staleHookSocket(t, path)
	ageDirectory()
	done := make(chan string, 1)
	go func() { done <- runFixtureHook(t.Context(), "claude", "SessionStart") }()
	time.Sleep(40 * time.Millisecond)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	server := fakePeer(t, path, func(_ int, dec *json.Decoder, enc *json.Encoder) {
		if peerHello(dec, enc) {
			hookFixtureReply(dec, enc, "SessionStart", "introduced")
		}
	})
	got := <-done
	server.Close()
	staleHookSocket(t, path)
	for _, state := range []string{"fresh stale", "aged stale", "aged missing"} {
		if state == "aged missing" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		limit := 300 * time.Millisecond
		if state == "fresh stale" {
			limit = 200 * time.Millisecond
		} else {
			ageDirectory()
		}
		start := time.Now()
		if output := runFixtureHook(t.Context(), "claude", "SessionStart"); output != "" || time.Since(start) >= limit {
			t.Fatalf("%s permanent outage: output=%q elapsed=%v", state, output, time.Since(start))
		}
	}
	if got != "introduced\n" {
		t.Fatalf("stale-socket recovery output = %q", got)
	}
}

func TestHookRecentShutdownUsesCallerBudget(t *testing.T) {
	t.Setenv("HERDR_PANE_ID", "pane")
	path := socketFixture(t)
	staleHookSocket(t, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 340*time.Millisecond)
	defer cancel()
	start := time.Now()
	out := runFixtureHook(ctx, "claude", "SessionStart")
	if elapsed := time.Since(start); out != "" || elapsed < 320*time.Millisecond || elapsed > 450*time.Millisecond {
		t.Fatalf("recent shutdown: output=%q elapsed=%v", out, elapsed)
	}
}

func TestHookRecoversFromSlowRestart(t *testing.T) {
	for _, tc := range []struct{ kind, event, output string }{
		{"claude", "SessionStart", "Introduction and pending messages"},
		{"codex", "Stop", "Pending messages after Stop"},
	} {
		t.Run(tc.event, func(t *testing.T) {
			t.Setenv("HERDR_PANE_ID", "pane")
			path := socketFixture(t)
			dir := filepath.Dir(path)
			recent := time.Now().Add(-5 * time.Second)
			if err := os.Chtimes(dir, recent, recent); err != nil {
				t.Fatal(err)
			}
			done := make(chan string, 1)
			go func() { done <- runFixtureHook(t.Context(), tc.kind, tc.event) }()
			time.Sleep(1500 * time.Millisecond)
			server := fakePeer(t, path, func(_ int, dec *json.Decoder, enc *json.Encoder) {
				if peerHello(dec, enc) {
					hookFixtureReply(dec, enc, tc.event, tc.output)
				}
			})
			got := <-done
			if err := server.Close(); err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-time.Minute)
			if err := os.Chtimes(dir, old, old); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if out := runFixtureHook(t.Context(), tc.kind, tc.event); out != "" || time.Since(start) >= 300*time.Millisecond {
				t.Fatalf("aged outage: output=%q elapsed=%v", out, time.Since(start))
			}
			if got != tc.output+"\n" {
				t.Fatalf("hook output during restart = %q", got)
			}
		})
	}
}

func TestHookDoesNotResendAfterLostReply(t *testing.T) {
	t.Setenv("HERDR_PANE_ID", "pane")
	var writes atomic.Int32
	fakePeer(t, socketFixture(t), func(i int, dec *json.Decoder, enc *json.Encoder) {
		if i == 0 {
			var req agentwire.Request
			if dec.Decode(&req) == nil {
				_ = enc.Encode(agentwire.Frame{ID: req.ID, Err: agentwire.Refuse("hub_unreachable")})
			}
			return
		}
		if peerHello(dec, enc) {
			var req agentwire.Request
			if dec.Decode(&req) == nil && req.Op == "hook" {
				writes.Add(1)
			}
		}
		// The client cannot know whether the hub handled the request.
	})
	if out := runFixtureHook(t.Context(), "codex", "Stop"); out != "" || writes.Load() != 1 {
		t.Fatalf("output=%q hook writes=%d, want exactly one write", out, writes.Load())
	}
}

type unreadableHookInput struct{}

func (unreadableHookInput) Read([]byte) (int, error) { panic("outside-pane hook read stdin") }

func TestOutsideHerdrHooksWithSocketListening(t *testing.T) {
	path := socketFixture(t)
	t.Setenv("HERDR_PANE_ID", "")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, event := range []string{"SessionStart", "Stop"} {
		start := time.Now()
		var out, stderr bytes.Buffer
		code := Run(t.Context(), []string{"hook", "claude", event}, unreadableHookInput{}, &out, &stderr)
		took := time.Since(start)
		if code != 0 || out.Len() != 0 || stderr.Len() != 0 || took >= 50*time.Millisecond {
			t.Fatal(event, took, code, out.String(), stderr.String())
		}
		t.Logf("%s outside herdr: %s", event, took)
	}
	l.SetDeadline(time.Now().Add(20 * time.Millisecond))
	if c, err := l.Accept(); err == nil {
		c.Close()
		t.Fatal("outside-herdr hook connected")
	}
}

func TestSocketUsesStateFallback(t *testing.T) {
	root := filepath.Dir(socketFixture(t))
	t.Setenv("NOCLIP_AGENT_SOCK", "")
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "runtime"))
	t.Setenv("XDG_STATE_HOME", root)
	paths := agentwire.SocketCandidates()
	if len(paths) != 2 || agentwire.Socket() != paths[0] {
		t.Fatal(paths)
	}
	if err := os.MkdirAll(filepath.Dir(paths[1]), 0700); err != nil {
		t.Fatal(err)
	}
	fakePeer(t, paths[1], func(_ int, dec *json.Decoder, enc *json.Encoder) { peerHello(dec, enc) })
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	c, err := connect(ctx, "cli", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.close()
}

func TestSendRetriesWithSameCID(t *testing.T) {
	path := socketFixture(t)
	cids := make(chan string, 2)
	fakePeer(t, path, func(i int, dec *json.Decoder, enc *json.Encoder) {
		if !peerHello(dec, enc) {
			return
		}
		var req agentwire.Request
		var send agentwire.Send
		if dec.Decode(&req) != nil || req.Op != "send" || json.Unmarshal(req.Params, &send) != nil {
			return
		}
		cids <- send.CID
		if i == 1 {
			_ = enc.Encode(agentwire.Frame{ID: req.ID, OK: json.RawMessage(`{"msg":"msg_test","thread":"thr_test","dup":true}`)})
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var out, errOut bytes.Buffer
	code := Run(ctx, []string{"msg", "send", "--to", "builder", "test"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || len(cids) != 2 || <-cids != <-cids {
		t.Fatal(code, out.String(), errOut.String())
	}
}

func TestStallIsUnreachableWithoutReplyCIDHint(t *testing.T) {
	path := socketFixture(t)
	for _, op := range []string{"send", "reply"} {
		t.Run(op, func(t *testing.T) {
			// A deadline after a successful hello exercises an actual stalled request.
			fakePeer(t, path, func(_ int, dec *json.Decoder, enc *json.Encoder) {
				if peerHello(dec, enc) {
					var req agentwire.Request
					_ = dec.Decode(&req)
					_ = dec.Decode(&req)
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Millisecond)
			defer cancel()
			args := []string{"msg", "send", "--to", "builder", "task"}
			if op == "reply" {
				args = []string{"msg", "reply", "msg_test", "reply"}
			}
			var stderr bytes.Buffer
			code := Run(ctx, args, strings.NewReader(""), io.Discard, &stderr)
			if code != 75 || strings.Contains(stderr.String(), "--cid") != (op == "send") {
				t.Fatal(code, stderr.String())
			}
		})
	}
}

func TestWaitAllowsLateTimeoutReply(t *testing.T) {
	path := socketFixture(t)
	fakePeer(t, path, func(_ int, dec *json.Decoder, enc *json.Encoder) {
		if !peerHello(dec, enc) {
			return
		}
		var req agentwire.Request
		if dec.Decode(&req) != nil || req.Op != "wait" {
			return
		}
		time.Sleep(450 * time.Millisecond)
		_ = enc.Encode(agentwire.Frame{ID: req.ID, Err: agentwire.Refuse("timeout")})
	})
	var stderr bytes.Buffer
	code := Run(t.Context(), []string{"msg", "wait", "--timeout", "50ms"}, strings.NewReader(""), io.Discard, &stderr)
	if code != 4 || !strings.Contains(stderr.String(), "no reply yet") {
		t.Fatal(code, stderr.String())
	}
}

func TestClaudeWakeDeadline(t *testing.T) {
	before := time.Now()
	ctx, cancel := claudeWakeContext(context.Background())
	defer cancel()
	after := time.Now()
	deadline, ok := ctx.Deadline()
	want := (claudeWakeTimeout - 400) * time.Second
	if !ok || deadline.Before(before.Add(want)) || deadline.After(after.Add(want)) {
		t.Fatalf("wake deadline in %s, want %s", deadline.Sub(before), want)
	}
}

func TestWakeRetriesFirstHelloTimeout(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	path := socketFixture(t)
	fakePeer(t, path, func(i int, dec *json.Decoder, enc *json.Encoder) {
		if i == 0 {
			var req agentwire.Request
			_ = dec.Decode(&req)
			_ = dec.Decode(&req)
			return
		}
		if !peerHello(dec, enc) {
			return
		}
		var req agentwire.Request
		if dec.Decode(&req) != nil || req.Op != "doorbell.wait" {
			return
		}
		_ = enc.Encode(agentwire.Frame{Push: "ring", Text: "doorbell"})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	terminal := terminal{err: &stderr}
	outcome := ""
	if code := terminal.wake(ctx, agentwire.Wake{SessionID: "fixture"}, &outcome); code != 2 || outcome != "ring" || stderr.String() != "doorbell\n" {
		t.Fatal(code, outcome, stderr.String())
	}
	if !retryable(net.ErrClosed) || !retryable(context.DeadlineExceeded) || retryable(errors.New("malformed response")) {
		t.Fatal("incorrect retry classification")
	}
}

func TestWakeAttributionRetryIsLimitedToStartup(t *testing.T) {
	refusal := agentwire.Refuse("not_an_agent")
	if !pendingWakeAttribution(refusal, true, false, true) {
		t.Fatal("startup waiter cannot recover")
	}
	for _, tc := range []struct{ startup, connected, within bool }{
		{false, false, true}, {true, true, true}, {true, false, false},
	} {
		if pendingWakeAttribution(refusal, tc.startup, tc.connected, tc.within) {
			t.Fatalf("unexpected retry: %+v", tc)
		}
	}
	if pendingWakeAttribution(agentwire.Refuse("nested_agent"), true, false, true) {
		t.Fatal("retried a nested agent")
	}
}

func TestInterruptedWaitOutput(t *testing.T) {
	opts, err := parse([]string{"--thread", "thr_test", "--from", "local/t7", "--timeout", "300s"}, "wait")
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	cli := terminal{out: &out, err: io.Discard, launcher: "/agent-bin/noclip"}
	msgs := []agentwire.InterruptMessage{{Msg: "m", From: "agent:local/t9", FromLabel: "builder", Thread: "thr_other", Bytes: 46}}
	want := "/agent-bin/noclip msg wait --thread thr_test --from local/t7 --timeout 300s"
	if code := cli.interrupted(opts, &agentwire.Interrupted{Msgs: msgs}); code != 5 ||
		!strings.Contains(out.String(), "from agent builder (local/t9) in thread thr_other. Nothing was read.") ||
		!strings.HasSuffix(out.String(), want+"\n") {
		t.Fatal(code, out.String())
	}
	out.Reset()
	more := append(msgs,
		agentwire.InterruptMessage{From: "agent:local/t9", FromLabel: "builder", Thread: "thr_second"},
		agentwire.InterruptMessage{From: "owner", Thread: "thr_owner"},
		agentwire.InterruptMessage{From: "agent:local/t1", FromLabel: "planner", Thread: "thr_third"},
		agentwire.InterruptMessage{From: "agent:local/t2", FromLabel: "helper", Thread: "thr_hidden"},
	)
	if code := cli.interrupted(opts, &agentwire.Interrupted{Msgs: more}); code != 5 ||
		!strings.Contains(out.String(), "5 other unread messages") || !strings.Contains(out.String(), "from the owner;") ||
		strings.Count(out.String(), "builder (local/t9)") != 1 || !strings.Contains(out.String(), "and 1 others") ||
		strings.Contains(out.String(), "thr_hidden") {
		t.Fatal(code, out.String())
	}
	cli.json = true
	out.Reset()
	if code := cli.interrupted(opts, &agentwire.Interrupted{Msgs: msgs}); code != 5 ||
		!strings.Contains(out.String(), `"resume":"`+want+`"`) || strings.Contains(out.String(), `"body"`) {
		t.Fatal(code, out.String())
	}
}

func TestAgySandboxConnectError(t *testing.T) {
	missing := &net.OpError{Op: "dial", Err: syscall.ENOENT}
	for _, tc := range []struct {
		name, comm, cmdline string
		blocked             bool
	}{
		{"agy sandbox init", "exe\n", "/opt/agy\x00", true},
		{"antigravity sandbox init", "exe\n", "/opt/antigravity\x00", true},
		{"other init", "exe\n", "/sbin/init\x00", false},
		{"regular agy init", "agy\n", "/opt/agy\x00", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := connectError(missing, func(path string) ([]byte, error) {
				switch path {
				case "/proc/1/comm":
					return []byte(tc.comm), nil
				case "/proc/1/cmdline":
					return []byte(tc.cmdline), nil
				default:
					t.Fatal(path)
				}
				return nil, os.ErrNotExist
			})
			var refusal *agentwire.Refusal
			if tc.blocked {
				if !errors.As(got, &refusal) || refusal.Code != "sandbox_blocked" || !strings.Contains(refusal.Message, "start agy without --sandbox and with enableTerminalSandbox off") || retryable(got) {
					t.Fatal(got)
				}
			} else if got != missing {
				t.Fatal(got)
			}
		})
	}
}

func TestAgyHookForwarding(t *testing.T) {
	const private = `,"cwd":"/private/cwd","workspacePaths":["/private/workspace"],"transcriptPath":"/private/transcript","artifactDirectoryPath":"/private/artifacts","last_assistant_message":"private","session_id":"private","toolCall":{"name":"private"},"modelName":"private"`
	for _, tc := range []struct {
		event, extra, want string
	}{
		{"SessionStart", `,"lastUserInput":"/compact","compact":true`, `{"conversationId":"session"}`},
		{"PreInvocation", `,"invocationNum":0,"lastUserInput":"/compact"`, `{"conversationId":"session","invocationNum":0,"compact":true}`},
		{"PreInvocation", `,"invocationNum":2,"lastUserInput":" /compact","compact":true`, `{"conversationId":"session","invocationNum":2}`},
		{"Stop", `,"executionNum":0,"fullyIdle":false,"terminationReason":"NO_TOOL_CALL","lastUserInput":"private"`, `{"conversationId":"session","executionNum":0,"fullyIdle":false,"terminationReason":"NO_TOOL_CALL"}`},
	} {
		t.Run(tc.event+tc.extra, func(t *testing.T) {
			t.Setenv("HERDR_PANE_ID", "p1")
			requests := make(chan agentwire.Request, 2)
			fakePeer(t, socketFixture(t), func(_ int, dec *json.Decoder, enc *json.Encoder) {
				for _, reply := range []string{`{}`, `{"stdout":"hook output"}`} {
					var req agentwire.Request
					if dec.Decode(&req) != nil {
						return
					}
					requests <- req
					if enc.Encode(agentwire.Frame{ID: req.ID, OK: json.RawMessage(reply)}) != nil {
						return
					}
				}
			})
			var out, stderr bytes.Buffer
			code := Run(t.Context(), []string{"hook", "agy", tc.event},
				strings.NewReader(`{"conversationId":"session"`+tc.extra+private+`}`), &out, &stderr)
			if code != 0 || out.String() != "hook output\n" || stderr.Len() != 0 || len(requests) != 2 {
				t.Fatal(code, out.String(), stderr.String(), len(requests))
			}
			hello, hook := <-requests, <-requests
			if hello.Op != "hello" || string(hello.Params) != `{"client":"hook","agent":"agy","v":2}` ||
				hook.Op != "hook" || string(hook.Params) != `{"event":"`+tc.event+`","input":`+tc.want+`}` {
				t.Fatalf("unexpected socket frames: %s %s", hello.Params, hook.Params)
			}
		})
	}
}

func TestUnknownAgyModeExitCode(t *testing.T) {
	var stderr bytes.Buffer
	cli := terminal{err: &stderr}
	if code := cli.failure(agentwire.Refuse("agy_mode_unknown"), "", ""); code != 75 ||
		!strings.Contains(stderr.String(), "retry shortly") {
		t.Fatal(code, stderr.String())
	}
}

func TestAgyPreInvocationBudgets(t *testing.T) {
	for _, tc := range []struct{ invocation, want string }{{"0", "ring\n"}, {"1", ""}} {
		t.Run(tc.invocation, func(t *testing.T) {
			t.Setenv("HERDR_PANE_ID", "p1")
			fakePeer(t, socketFixture(t), func(_ int, dec *json.Decoder, enc *json.Encoder) {
				time.Sleep(700 * time.Millisecond)
				if !peerHello(dec, enc) {
					return
				}
				var req agentwire.Request
				if dec.Decode(&req) == nil {
					_ = enc.Encode(agentwire.Frame{ID: req.ID, OK: json.RawMessage(`{"stdout":"ring"}`)})
				}
			})
			var out, stderr bytes.Buffer
			body := `{"conversationId":"resumed","invocationNum":` + tc.invocation + "}"
			code := Run(t.Context(), []string{"hook", "agy", "PreInvocation"}, strings.NewReader(body), &out, &stderr)
			if code != 0 || out.String() != tc.want || stderr.Len() != 0 {
				t.Fatal(code, out.String(), stderr.String())
			}
		})
	}
}
