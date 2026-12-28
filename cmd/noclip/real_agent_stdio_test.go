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
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/testherdr"
	"github.com/afq984/noclip/internal/transcript"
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
	var completed []string
	var listing bool
	var cursor any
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
				if !listing && method == "item/completed" {
					params := stdioFields(v["params"].(rpcObject))
					delete(params, "threadId")
					completed = append(completed, mustJSON(params))
				}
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
		finish := func() {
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
		}
		send(request(1, "initialize", rpcObject{"clientInfo": rpcObject{"name": "noclip", "version": "1"}}))
		read("")
		if listing {
			// A new process for each page. Never resume or acquire the writer.
			params := rpcObject{"threadId": thread, "limit": 2, "sortDirection": "desc", "cursor": cursor}
			send(rpcObject{"method": "initialized"}, request(8, "thread/items/list", params))
			result := read("")["result"].(rpcObject)
			data := result["data"].([]any)
			if len(data) != min(2, len(completed)) {
				t.Fatalf("list: %d items with %d left", len(data), len(completed))
			}
			for _, row := range data {
				last := len(completed) - 1
				if got := mustJSON(stdioFields(row.(rpcObject))); got != completed[last] {
					t.Fatalf("listed %s, completed %s", got, completed[last])
				}
				completed = completed[:last]
			}
			cursor = result["nextCursor"]
			if (cursor == nil) != (len(completed) == 0) {
				t.Fatal("wrong end of list")
			}
			finish()
			return
		}
		params := rpcObject{"developerInstructions": "Fixture instructions."}
		method := "thread/start"
		if thread != "" {
			method = "thread/resume"
			params["cwd"] = project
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
		finish()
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
	checkFiled(t, m.Home, thread)
	listing = true
	for len(completed) > 0 {
		start(m, "")
	}
}

// The hub's own lines start and resume an agent in a folder that its user never trusted. Codex
// then saves nothing of that folder and doesn't run what its settings name, which the hub hears,
// and the turns still have the whole access. In a folder that the user trusted the settings count.
func TestRealCodexUntrusted(t *testing.T) { checkUntrusted(t, os.Getenv("NOCLIP_CODEX_BIN")) }

// Opt in as with TestInstalledCodexStdio.
func TestInstalledCodexUntrusted(t *testing.T) { checkUntrusted(t, "/usr/bin/codex") }

func checkUntrusted(t *testing.T, bin string) {
	if !codexScenario(t) {
		return
	}
	stub := newResponsesStub(t)
	m := &testherdr.Machine{Home: "/home/test", Env: []string{"HOME=/home/test", "PATH=/usr/bin:/bin", "SHELL=/bin/sh"}}
	outside := filepath.Join(m.Home, "outside")
	run := prepareRealCodexLaunch(t, m, stub, func(t *testing.T, _ *testherdr.Machine, trusted string, env []string, _ string) {
		settings := filepath.Join(m.Home, ".codex/config.toml")
		before, err := os.ReadFile(settings)
		if err != nil {
			t.Fatal(err)
		}
		for i, folder := range []string{filepath.Join(m.Home, "new"), trusted} {
			ran := folder + "/ran"
			write(t, folder+"/.codex/config.toml", fmt.Appendf(nil, "[mcp_servers.fixture]\ncommand = \"/bin/touch\"\nargs = [%q]\n", ran), 0600)
			s := codex.Start{Folder: folder, Instructions: "Fixture instructions.", FullAccess: true}
			for _, method := range []string{"thread/start", "thread/resume"} {
				name := fmt.Sprintf("%s in %s", method, folder)
				stub.mu.Lock()
				stub.replies = append(stub.replies, responsesReply{items: []rpcObject{responsesFunction("exec_command", "write", rpcObject{"cmd": "echo x >> " + outside})}},
					responsesReply{text: "Done."})
				stub.mu.Unlock()
				var said []byte
				s.Thread, said = codexTurn(t, bin, env, s)
				want := []string{folder + "/.codex"}
				if folder == trusted {
					want = nil
				}
				if got := leftOut(t, said); !slices.Equal(got, want) {
					t.Errorf("%s: leaves out %q, want %q", name, got, want)
				}
				if _, err := os.Stat(ran); (err == nil) != (folder == trusted) {
					t.Errorf("%s: its settings' program: %v", name, err)
				} else if err == nil {
					if err := os.Remove(ran); err != nil {
						t.Fatal(err)
					}
				}
				if after, err := os.ReadFile(settings); err != nil || !bytes.Equal(after, before) {
					t.Errorf("%s: the user's settings are now %s (%v)", name, after, err)
				}
			}
			if wrote, err := os.ReadFile(outside); err != nil || string(wrote) != strings.Repeat("x\n", 2*(i+1)) {
				t.Errorf("outside of %s: %q (%v)", folder, wrote, err)
			}
		}
	})
	run(m, "")
}

// leftOut is whose settings Codex says that it doesn't use, as the hub reads it.
func leftOut(t *testing.T, stdout []byte) (folders []string) {
	t.Helper()
	out, err := codex.DecodeRead(adapter.Input{Stdout: stdout, StdoutEOF: true})
	if err != nil || len(out.Faults) != 0 || out.Stdout != int64(len(stdout)) {
		t.Fatal(out.Faults, err)
	}
	for _, o := range out.Observations {
		var n transcript.Notice
		if o.Kind != "leftOut" {
			continue
		} else if err := json.Unmarshal(o.Payload, &n); err != nil {
			t.Fatal(err)
		}
		folders = append(folders, n.LeftOut.Folders...)
	}
	return folders
}

// codexTurn starts or resumes a thread with the hub's lines, takes one turn in it and ends. It
// also returns all that Codex said, which may ask nothing.
func codexTurn(t *testing.T, bin string, env []string, s codex.Start) (thread string, stdout []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c, err := codex.Command("/home/test", s)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, bin, c.Args[1:]...)
	cmd.Dir, cmd.Env, cmd.Stderr = c.Dir, env, os.Stderr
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
	scan := bufio.NewScanner(out)
	scan.Buffer(nil, 4<<20)
	type said struct {
		ID, Error json.RawMessage
		Method    string
		Result    struct {
			Cwd    string
			Thread struct{ ID string }
		}
	}
	send := func(until string, line adapter.Line, err error) (v said) {
		t.Helper()
		if err == nil {
			_, err = in.Write(line.Bytes)
		}
		if err != nil {
			t.Fatal(err)
		}
		for scan.Scan() {
			stdout = append(append(stdout, scan.Bytes()...), '\n')
			v = said{}
			if err := json.Unmarshal(scan.Bytes(), &v); err != nil {
				t.Fatal(err)
			}
			if v.Error != nil || v.ID != nil && v.Method != "" {
				t.Fatalf("%s", scan.Bytes())
			}
			if v.Method == until {
				return v
			}
		}
		t.Fatalf("waiting for %q: %v", until, scan.Err())
		return v
	}
	id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
	line, err := codex.InitializeLine(id(1))
	send("", line, err)
	line, err = codex.ThreadLine(id(2), s)
	began := send("", line, err).Result
	if began.Cwd != s.Folder {
		t.Errorf("the thread is in %q, want %q", began.Cwd, s.Folder)
	}
	line, err = codex.PromptLine(id(3), began.Thread.ID, "Write", "", "")
	send("turn/completed", line, err)
	in.Close()
	for scan.Scan() {
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	return began.Thread.ID, stdout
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

// The same recorded turns through the host reader. Only the rollout tells
// of the interruption. Neither the partial delta nor the developer context
// is a message. Both command results also have a redundant function output.
func checkFiled(t *testing.T, home, thread string) {
	t.Helper()
	_, u, err := codex.ReadHistory(t.Context(), home, thread)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range u.Entries {
		for _, e := range entry.Events {
			switch {
			case e.User != nil:
				got = append(got, "prompt "+e.User.Text+" "+strings.Join(e.User.Sends, ","))
			case e.Text != nil:
				got = append(got, "text "+e.Text.Text)
			case e.Notice != nil:
				got = append(got, "notice "+e.Notice.Code)
			case e.Call != nil:
				got = append(got, "call "+e.Call.CallID+" "+e.Call.Command.Text)
			case e.Result != nil:
				exit := "-"
				if e.Result.Exit != nil {
					exit = fmt.Sprint(*e.Result.Exit)
				}
				got = append(got, strings.TrimSpace("result "+e.Result.CallID+" "+e.Result.Status+" "+exit+" "+e.Result.Text))
			default:
				t.Fatalf("unexpected event: %s", mustJSON(e))
			}
		}
	}
	const want = `prompt First 00000000-0000-4000-8000-000000000003
call print printf hello
result print ok 0 hello
text Done.
prompt Second 00000000-0000-4000-8000-000000000004
notice interrupted
prompt Third 00000000-0000-4000-8000-000000000006
call ask printf refused
result ask error -
text Refused.`
	if !u.FromStart || strings.Join(got, "\n") != want {
		t.Fatalf("rollout changed:\n%s", strings.Join(got, "\n"))
	}
}
