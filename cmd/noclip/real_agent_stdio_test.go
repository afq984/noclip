package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/testherdr"
)

//go:embed testdata/codex-stdio.txt
var stdioTrace string

type rpcObject = map[string]any

func TestRealCodexStdio(t *testing.T) { checkStdio(t, os.Getenv("NOCLIP_CODEX_BIN")) }

// Opt in with --test_arg=-test.run=^TestInstalledCodexStdio$ on the
// real_agent_codex_test target. The same namespace hides the real home.
func TestInstalledCodexStdio(t *testing.T) { checkStdio(t, "/usr/bin/codex") }

func checkStdio(t *testing.T, bin string) {
	if !codexScenario(t) {
		return
	}
	command := func(id string, args rpcObject) responsesReply {
		return responsesReply{items: []rpcObject{responsesFunction("exec_command", id, args)}}
	}
	stub := newResponsesStub(t,
		command("print", rpcObject{"cmd": "printf hello"}),
		responsesReply{text: "Done."},
		responsesReply{text: "W", slow: true},
		command("ask", rpcObject{"cmd": "printf refused", "sandbox_permissions": "require_escalated", "justification": "Print a fixture sentinel"}),
		responsesReply{text: "Refused."},
	)
	var broken atomic.Bool
	provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/responses" && !broken.Swap(true) {
			// End the first stream early. Only the server retries.
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"broken\"}}\n\n")
			return
		}
		stub.ServeHTTP(w, r)
	})
	m := &testherdr.Machine{Home: "/home/test", Env: []string{"HOME=/home/test", "PATH=/usr/bin:/bin", "SHELL=/bin/sh"}}
	var trace strings.Builder
	var thread string
	start := prepareRealCodexLaunch(t, m, provider, func(t *testing.T, _ *testherdr.Machine, project string, env []string, _ string) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "app-server", "--stdio")
		cmd.Dir, cmd.Env, cmd.Stderr = project, env, os.Stderr
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		scan := bufio.NewScanner(out)
		scan.Buffer(nil, 4<<20)
		send := func(lines ...rpcObject) {
			var buf bytes.Buffer
			for _, v := range lines {
				fmt.Fprintln(&buf, mustJSON(v))
				fmt.Fprintln(&trace, ">", mustJSON(v))
			}
			if _, err := in.Write(buf.Bytes()); err != nil {
				t.Fatal(err)
			}
		}
		read := func(until string) rpcObject {
			for scan.Scan() {
				var v rpcObject
				if err := json.Unmarshal(scan.Bytes(), &v); err != nil {
					t.Fatal(err)
				}
				method, _ := v["method"].(string)
				switch method {
				case "", "turn/started", "turn/completed", "item/started", "item/completed", "item/agentMessage/delta", "item/commandExecution/requestApproval", "serverRequest/resolved", "error":
					fmt.Fprintln(&trace, "<", mustJSON(stdioFields(v)))
				default:
					if v["id"] != nil {
						t.Fatalf("unexpected request %q", method)
					}
				}
				if v["error"] != nil {
					t.Fatal(v["error"])
				}
				if method == until {
					return v
				}
			}
			t.Fatalf("waiting for %s: %v", until, scan.Err())
			return nil
		}
		request := func(n int, method string, params rpcObject) rpcObject {
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
			if method == "turn/start" {
				params["clientUserMessageId"] = id
			}
			return rpcObject{"id": method + ":" + id, "method": method, "params": params}
		}
		prompt := func(n int, text string) rpcObject {
			return request(n, "turn/start", rpcObject{"threadId": thread, "input": []rpcObject{{"type": "text", "text": text, "text_elements": []any{}}}})
		}
		send(request(1, "initialize", rpcObject{"clientInfo": rpcObject{"name": "noclip", "version": "1"}}))
		read("")
		params := rpcObject{"cwd": project, "developerInstructions": "Fixture instructions."}
		method := "thread/start"
		if thread != "" {
			method = "thread/resume"
			params["threadId"] = thread
			params["excludeTurns"] = true
		}
		send(rpcObject{"method": "initialized"}, request(2, method, params))
		got := read("")["result"].(rpcObject)["thread"].(rpcObject)["id"].(string)
		if thread == "" {
			thread = got
			send(prompt(3, "First"))
			read("")
			// Hold the text here. A second turn/start while busy could join the first turn.
			held := "Second"
			read("turn/completed")
			send(prompt(4, held))
			turn := read("")["result"].(rpcObject)["turn"].(rpcObject)["id"]
			read("item/agentMessage/delta")
			send(request(5, "turn/interrupt", rpcObject{"threadId": thread, "turnId": turn}))
			read("turn/completed")
		} else {
			if thread != got {
				t.Fatal("changed thread")
			}
			send(prompt(6, "Third"))
			ask := read("item/commandExecution/requestApproval")
			send(rpcObject{"id": ask["id"], "error": rpcObject{"code": -32601, "message": "Unsupported request"}})
			read("turn/completed")
		}
		in.Close()
		for scan.Scan() {
			t.Errorf("unexpected output after completion")
		}
		if err := scan.Err(); err != nil {
			t.Error(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	})
	start(m, "")
	start(m, "")
	// Substitute stable UUIDs consistently across both processes. The
	// fixed line IDs above are already stable.
	ids := map[string]string{}
	got := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`).ReplaceAllStringFunc(trace.String(), func(id string) string {
		if strings.HasPrefix(id, "00000000-") {
			return id
		}
		if ids[id] == "" {
			ids[id] = fmt.Sprintf("10000000-0000-4000-8000-%012d", len(ids)+1)
		}
		return ids[id]
	})
	if got != stdioTrace {
		t.Fatalf("stdio trace changed:\n%s", got)
	}
}

// Keep only the fields used in these exchanges. No machine identifiers,
// model names, paths from the server, timestamps or process IDs.
func stdioFields(v rpcObject) rpcObject {
	out := rpcObject{}
	for k, val := range v {
		switch k {
		case "id", "method", "threadId", "turnId", "itemId", "requestId", "type", "clientId", "status", "text", "content", "delta", "command", "exitCode", "aggregatedOutput", "message", "code", "willRetry", "platformOs":
			out[k] = val
		case "result", "params", "thread", "turn", "item", "error":
			if obj, ok := val.(rpcObject); ok {
				out[k] = stdioFields(obj)
			} else {
				out[k] = val
			}
		}
	}
	return out
}
