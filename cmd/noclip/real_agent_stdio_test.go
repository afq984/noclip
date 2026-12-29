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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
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

// The agent uses its folder's settings for this process alone.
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
		repo := filepath.Join(m.Home, "a repo.with dots")
		cmd := exec.Command("/usr/bin/jj", "git", "init", repo)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("jj git init: %s (%v)", out, err)
		}
		denied := filepath.Join(m.Home, "denied")
		worktree := filepath.Join(m.Home, "linked tree")
		git := func(args ...string) {
			t.Helper()
			cmd := exec.Command("/usr/bin/git", args...)
			cmd.Env = env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %q: %s (%v)", args, out, err)
			}
		}
		module := filepath.Join(m.Home, "module")
		parent := filepath.Join(m.Home, "parent")
		git("init", module)
		git("-C", module, "-c", "user.name=Fixture", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-m", "fixture")
		for _, dir := range []string{parent, denied} {
			git("init", dir)
			git("-C", dir, "-c", "protocol.file.allow=always", "submodule", "add", module, "child")
		}
		git("-C", denied, "worktree", "add", "--orphan", "-b", "linked", worktree)
		bare := filepath.Join(m.Home, "bare.git")
		bareTree := filepath.Join(m.Home, "bare tree")
		git("init", "--bare", bare)
		git("-C", bare, "worktree", "add", "--orphan", "-b", "linked", bareTree)
		separate := filepath.Join(m.Home, "separate")
		git("init", "--separate-git-dir", filepath.Join(m.Home, "metadata"), separate)
		linked := filepath.Join(m.Home, "symlink")
		git("init", linked)
		if err := os.Rename(linked+"/.git", linked+"/metadata"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("metadata", linked+"/.git"); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(settings)
		if err != nil {
			t.Fatal(err)
		}
		before = fmt.Appendf(before, "\n[projects.%q]\ntrust_level = \"untrusted\"\n", denied)
		write(t, settings, before, 0600)
		for i, tc := range []struct {
			folder string
			runs   bool
		}{
			{filepath.Join(m.Home, "new"), true}, {trusted, true}, {repo, true}, {filepath.Join(repo, "sub"), true},
			{denied, false}, {worktree, false}, {filepath.Join(m.Home, "del\x7fx"), true},
			{parent + "/child", true}, {denied + "/child", false}, {bareTree, true}, {separate, true}, {linked, true},
		} {
			folder := tc.folder
			ran := folder + "/ran"
			if strings.Contains(folder, "\x7f") {
				ran = filepath.Join(m.Home, "ran-del")
			}
			write(t, folder+"/.codex/config.toml", fmt.Appendf(nil, "[mcp_servers.fixture%d]\ncommand = \"/bin/touch\"\nargs = [%q]\n", i, ran), 0600)
			s := codex.Start{Folder: folder, Instructions: "Fixture instructions.", FullAccess: true}
			for _, method := range []string{"thread/start", "thread/resume"} {
				name := fmt.Sprintf("%s in %s", method, folder)
				stub.mu.Lock()
				stub.replies = append(stub.replies, responsesReply{items: []rpcObject{responsesFunction("exec_command", "write", rpcObject{"cmd": "echo x >> " + outside})}},
					responsesReply{text: "Done."})
				stub.mu.Unlock()
				s.Thread = codexTurn(t, bin, env, s)
				if _, err := os.Stat(ran); (err == nil) != tc.runs {
					t.Errorf("%s: its settings' program: %v", name, err)
				} else if err == nil {
					if err := os.Remove(ran); err != nil {
						t.Fatal(err)
					}
				}
				if filepath.Dir(folder) == repo {
					if err := os.Remove(repo + "/ran"); err != nil {
						t.Errorf("%s: missing repository settings: %v", name, err)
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

// codexTurn starts or resumes a thread and takes one turn with the hub's lines.
func codexTurn(t *testing.T, bin string, env []string, s codex.Start) string {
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
	line, err = codex.PromptLine(id(3), began.Thread.ID, "Write", nil, "", "")
	send("turn/completed", line, err)
	in.Close()
	for scan.Scan() {
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	return began.Thread.ID
}

// What Codex does with the hub's lines for its commands, as the hub's reader takes it, and what its
// file and so the page has of them afterwards.
func TestRealCodexCommands(t *testing.T) {
	if !codexScenario(t) {
		return
	}
	stub := newResponsesStub(t, responsesReply{text: "Done."}, responsesReply{text: "Tidied."}, responsesReply{text: "A summary."},
		responsesReply{text: "All good.", slow: true}, responsesReply{text: "After."})
	m := &testherdr.Machine{Home: "/home/test", Env: []string{"HOME=/home/test", "PATH=/usr/bin:/bin", "SHELL=/bin/sh"}}
	run := prepareRealCodexLaunch(t, m, stub, func(t *testing.T, _ *testherdr.Machine, folder string, env []string, _ string) {
		skill := filepath.Join(folder, ".codex/skills/tidy/SKILL.md")
		write(t, skill, []byte("---\nname: tidy\ndescription: Tidies.\n---\nPut every book back.\n"), 0600)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		s := codex.Start{Folder: folder, Instructions: "Fixture instructions.", FullAccess: true}
		c, err := codex.Command(m.Home, s)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, os.Getenv("NOCLIP_CODEX_BIN"), c.Args[1:]...)
		cmd.Dir, cmd.Env, cmd.Stderr = c.Dir, env, os.Stderr
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		scan := bufio.NewScanner(out)
		scan.Buffer(nil, 4<<20)
		id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
		var at adapter.Checkpoint
		// reads takes frames one by one, as from the hub's records, until there is such an observation.
		reads := func(kind string) adapter.Observation {
			t.Helper()
			for scan.Scan() {
				got, err := codex.DecodeRead(adapter.Input{Checkpoint: at, Stdout: append(bytes.Clone(scan.Bytes()), '\n')})
				if err != nil || len(got.Faults) > 0 {
					t.Fatalf("%s: %v %v", scan.Bytes(), got.Faults, err)
				}
				at = adapter.Checkpoint{Stdout: at.Stdout + got.Stdout, Version: got.Version, State: got.State}
				for _, o := range got.Observations {
					if o.Kind == "fault" || o.Kind == "declined" {
						t.Fatalf("%s: %s", o.Kind, scan.Bytes())
					}
					if o.Kind == kind {
						return o
					}
				}
			}
			t.Fatalf("waiting for %q: %v", kind, scan.Err())
			return adapter.Observation{}
		}
		send := func(line adapter.Line, err error) {
			t.Helper()
			if err == nil {
				_, err = in.Write(line.Bytes)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		send(codex.InitializeLine(id(1)))
		reads("control")
		send(codex.ThreadLine(id(2), s))
		thread := reads("session").Correlation
		send(codex.SkillsLine(id(3), folder, 0))
		var said struct{ Commands []codex.SlashCommand }
		if err := json.Unmarshal(reads("commands").Payload, &said); err != nil {
			t.Fatal(err)
		}
		if len(said.Commands) < 3 || said.Commands[0].Name != "tidy" || said.Commands[0].Path != skill || !said.Commands[0].Own || said.Commands[1].Name != codex.Compact {
			t.Errorf("lists %+v", said.Commands)
		}
		send(codex.PromptLine(id(4), thread, "First", nil, "", ""))
		reads("result")
		send(codex.PromptLine(id(5), thread, "/tidy up", &codex.Skill{Name: "tidy", Path: skill}, "", ""))
		reads("result")

		began := func(o adapter.Observation, line int, command string) {
			t.Helper()
			var p struct{ Command string }
			if json.Unmarshal(o.Payload, &p); o.Correlation != id(line) || p.Command != command || o.Turn == "" {
				t.Errorf("%s is taken as %+v", command, o)
			}
		}
		send(codex.CompactLine(id(6), thread))
		compact := reads("receipt")
		began(compact, 6, codex.Compact)
		if end := reads("result"); end.Turn != compact.Turn || !strings.Contains(string(end.Payload), `"completed"`) {
			t.Errorf("the compact ends as %+v", end)
		}
		send(codex.ReviewLine(id(7), thread, "the README"))
		review := reads("receipt")
		began(review, 7, codex.Review)
		var names string
		for told := false; !told; names, told = codex.OpenTurn(at.State, review.Turn) {
			if !scan.Scan() {
				t.Fatal("the review names no turn within")
			}
			got, err := codex.DecodeRead(adapter.Input{Checkpoint: at, Stdout: append(bytes.Clone(scan.Bytes()), '\n')})
			if err != nil || len(got.Observations) > 0 {
				t.Fatalf("%s: %+v %v", scan.Bytes(), got.Observations, err)
			}
			at = adapter.Checkpoint{Stdout: at.Stdout + got.Stdout, Version: got.Version, State: got.State}
		}
		if names == review.Turn {
			t.Error("the turn within has the name of the review's")
		}
		for len(stub.snapshot()) < 4 && ctx.Err() == nil { // else the next prompt gets the reviewer's reply
			time.Sleep(10 * time.Millisecond)
		}
		send(codex.InterruptLine(id(8), thread, names))
		if end := reads("result"); end.Turn != review.Turn || !strings.Contains(string(end.Payload), `"interrupted"`) {
			t.Errorf("the review ends as %+v", end)
		}
		send(codex.PromptLine(id(9), thread, "Next", nil, "", ""))
		reads("result")
		// A skill that comes later is told.
		write(t, filepath.Join(folder, ".codex/skills/sweep/SKILL.md"), []byte("---\nname: sweep\ndescription: Sweeps.\n---\nSweep.\n"), 0600)
		for listed, _ := codex.Lists(at.State); listed; listed, _ = codex.Lists(at.State) {
			if !scan.Scan() {
				t.Fatal("no word of the new skill")
			}
			got, _ := codex.DecodeRead(adapter.Input{Checkpoint: at, Stdout: append(bytes.Clone(scan.Bytes()), '\n')})
			at = adapter.Checkpoint{Stdout: at.Stdout + got.Stdout, Version: got.Version, State: got.State}
		}
		in.Close()
		for scan.Scan() {
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}

		v := codex.NewView(m.Home, thread)
		if _, _, err := v.Refresh(t.Context(), codex.Said{Begun: map[string]codex.Begun{compact.Turn: {Line: id(6), Command: codex.Compact}, review.Turn: {Line: id(7), Command: codex.Review}}}); err != nil {
			t.Fatal(err)
		}
		u, _ := v.Since(0)
		var page []string
		for _, entry := range u.Entries {
			for _, e := range entry.Events {
				switch {
				case e.User != nil:
					page = append(page, "> "+e.User.Text)
				case e.Text != nil:
					page = append(page, e.Text.Text)
				case e.Boundary != nil:
					page = append(page, "-- "+e.Boundary.Type)
				case e.Notice != nil:
					page = append(page, "! "+e.Notice.Code)
				}
			}
		}
		if got, want := strings.Join(page, " | "), "> First | Done. | > /tidy up | Tidied. | -- compaction | > /review the README | Review was interrupted. Please re-run /review and wait for it to complete. | ! interrupted | > Next | After."; got != want {
			t.Errorf("the page has %s\nwant %s", got, want)
		}
	})
	run(m, "")
	requests := stub.snapshot()
	if len(requests) != 5 || !strings.Contains(mustJSON(requests[1].Input), "Put every book back.") || strings.Contains(mustJSON(requests[0].Input), "Put every book back.") {
		t.Errorf("%d requests, the skill's %s", len(requests), mustJSON(requests[min(1, len(requests)-1)].Input))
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
