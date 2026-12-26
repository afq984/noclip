package agy

import (
	"fmt"
	"strings"
	"testing"
)

const session = "10000000-0000-4000-8000-000000000001"

func id(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }

func TestCommand(t *testing.T) {
	s := Start{Folder: "/work", Programs: "/run/programs"}
	cmd, err := Command("/home/test", s)
	if err != nil || cmd.Dir != s.Folder || strings.Join(cmd.Args, " ") != "/home/test/.local/bin/agy acp --stdio" ||
		strings.Join(cmd.Env, " ") != "HOME=/home/test PATH=/run/programs:/usr/local/bin:/usr/bin:/bin LANG=C.UTF-8" {
		t.Fatal(cmd, err)
	}
	s.SkipPermissions = true
	cmd, err = Command("/home/test", s)
	if err != nil || strings.Join(cmd.Args, " ") != "/home/test/.local/bin/agy acp --stdio --dangerously-skip-permissions" {
		t.Fatal(cmd, err)
	}
	for _, bad := range []string{"relative", "/foo/..", "/tmp\x00", "/\xff"} {
		if _, err := Command(bad, s); err == nil {
			t.Error("accepted home", bad)
		}
	}
	s.Programs = "/run/bin:/tmp"
	if _, err := Command("/home/test", s); err == nil {
		t.Error("accepted PATH list")
	}
}

func TestHandshake(t *testing.T) {
	line, err := InitializeLine(id(1))
	if err != nil || line.ID != id(1) || string(line.Bytes) != `{"id":"initialize:`+id(1)+`","jsonrpc":"2.0","method":"initialize","params":{"clientCapabilities":{},"protocolVersion":1}}`+"\n" {
		t.Fatal(line, err)
	}
	s := Start{Folder: "/work", Instructions: "start"}
	if _, err := SessionLine(id(2), s, Capabilities{}); err == nil {
		t.Fatal("unadvertised append")
	}
	line, err = SessionLine(id(2), s, Capabilities{Append: true})
	if err != nil || !strings.Contains(string(line.Bytes), `"params":{"_meta":{"antigravity":{"systemPrompt":{"append":"start"}}},"cwd":"/work","mcpServers":[]}`) {
		t.Fatal(string(line.Bytes), err)
	}
	s.Instructions, s.Session = "", session
	if _, err := SessionLine(id(2), s, Capabilities{}); err == nil {
		t.Fatal("unadvertised resume")
	}
	line, err = SessionLine(id(2), s, Capabilities{Resume: true})
	if err != nil || !strings.Contains(string(line.Bytes), `"method":"session/resume","params":{"cwd":"/work","mcpServers":[],"sessionId":"`+session+`"}`) {
		t.Fatal(string(line.Bytes), err)
	}
	for _, bad := range []Start{{Folder: "."}, {Folder: "/work", Session: "invalid"}, {Folder: "/work", Instructions: "\xff"}} {
		if _, err := SessionLine(id(2), bad, Capabilities{true, true}); err == nil {
			t.Error("accepted invalid start", bad)
		}
	}
}

func TestPromptAndCancel(t *testing.T) {
	line, err := PromptLine(id(3), session, "a\nb")
	if err != nil || string(line.Bytes) != `{"id":"session/prompt:`+id(3)+`","jsonrpc":"2.0","method":"session/prompt","params":{"prompt":[{"text":"a\nb","type":"text"}],"sessionId":"`+session+`"}}`+"\n" {
		t.Fatal(string(line.Bytes), err)
	}
	line, err = InterruptLine(id(4), session)
	if err != nil || line.ID != id(4) || string(line.Bytes) != `{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"`+session+`"}}`+"\n" {
		t.Fatal(string(line.Bytes), err)
	}
	if _, err := InterruptLine(id(4), ""); err == nil {
		t.Error("missing session")
	}
	for _, v := range [][3]string{{"bad", session, "x"}, {id(1), "", "x"}, {id(1), session, ""}, {id(1), session, "\xff"}} {
		if _, err := PromptLine(v[0], v[1], v[2]); err == nil {
			t.Error("accepted", v)
		}
	}
}

func TestRefuse(t *testing.T) {
	for _, q := range []string{`"1"`, "1", "9007199254740993", `"a\nb"`, `"session/prompt:` + id(1) + `"`} {
		line, err := RefuseLine(id(5), q)
		if err != nil || line.ID != id(5) || string(line.Bytes) != `{"error":{"code":-32601,"message":"Unsupported request"},"id":`+q+`,"jsonrpc":"2.0"}`+"\n" {
			t.Fatal(string(line.Bytes), err)
		}
	}
	for _, bad := range []string{"null", "false", "1.5", "", `1,"result":{}`, strings.Repeat("1", 257), `"` + strings.Repeat("s", 257) + `"`} {
		if _, err := RefuseLine(id(5), bad); err == nil {
			t.Error("accepted", bad)
		}
	}
}
