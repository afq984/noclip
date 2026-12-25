package claude

import (
	"errors"
	"reflect"
	"regexp"
	"testing"
)

const testSession = "11111111-2222-4333-8444-555555555555"

func testStart(op Operation, snap Snapshot) Start {
	return Start{Operation: op, Session: testSession, Folder: "/home/u/project", Mode: ModeNoAsk,
		StockText: "Stock start-up text.", Snapshot: snap}
}

func TestCommand(t *testing.T) {
	head := []string{"/home/u/.local/bin/claude", "-p", "--input-format", "stream-json", "--output-format", "stream-json",
		"--verbose", "--replay-user-messages", "--include-partial-messages", "--permission-prompt-tool", "stdio",
		"--permission-mode", "bypassPermissions"}
	stock := []string{"--append-system-prompt", "Stock start-up text."}
	cat := func(parts ...[]string) []string {
		var out []string
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	for _, c := range []struct {
		name  string
		start Start
		args  []string
	}{
		{"create", testStart(Create, SnapshotDefault), cat(head, stock, []string{"--session-id", testSession})},
		{"attach", testStart(Attach, SnapshotOff), cat(head, stock, []string{"--resume", testSession, "--system-prompt-snapshot", "off"})},
		{"resume", testStart(Resume, SnapshotDefault), cat(head, stock, []string{"--resume", testSession})},
		{"resume attached", testStart(Resume, SnapshotOff), cat(head, stock, []string{"--resume", testSession, "--system-prompt-snapshot", "off"})},
	} {
		cmd, err := Command("/home/u", c.start)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !reflect.DeepEqual(cmd.Args, c.args) {
			t.Errorf("%s args:\n got %q\nwant %q", c.name, cmd.Args, c.args)
		}
		// The complete environment: never nil, which would inherit the box process's.
		env := []string{"HOME=/home/u", "PATH=/home/u/.local/bin:/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8", "DISABLE_AUTOUPDATER=1"}
		if cmd.Env == nil || !reflect.DeepEqual(cmd.Env, env) || cmd.Dir != "/home/u/project" {
			t.Errorf("%s env %q dir %q", c.name, cmd.Env, cmd.Dir)
		}
	}
	s := testStart(Create, SnapshotDefault)
	s.Programs = "/run/noclip/bin"
	if cmd, err := Command("/home/u", s); err != nil ||
		cmd.Env[1] != "PATH=/run/noclip/bin:/home/u/.local/bin:/usr/local/bin:/usr/bin:/bin" {
		t.Errorf("programs: %q %v", cmd.Env, err)
	}
	for _, bad := range []string{"bin", "/a:/b"} {
		s.Programs = bad
		if _, err := Command("/home/u", s); !errors.Is(err, ErrStart) {
			t.Errorf("programs %q: %v", bad, err)
		}
	}
	s.Programs = ""
	s.Model, s.Effort = "some-model", "low"
	cmd, err := Command("/home/u", s)
	if err != nil || !reflect.DeepEqual(cmd.Args[13:17], []string{"--model", "some-model", "--effort", "low"}) {
		t.Errorf("model and effort: %q %v", cmd.Args, err)
	}
	s.Effort = "--low"
	if _, err := Command("/home/u", s); !errors.Is(err, ErrStart) {
		t.Error("an effort that reads as a flag:", err)
	}
}

func TestCommandRefuses(t *testing.T) {
	for name, change := range map[string]func(*Start){
		"create without snapshots": func(s *Start) { s.Snapshot = SnapshotOff },
		"attach with snapshots":    func(s *Start) { s.Operation, s.Snapshot = Attach, SnapshotDefault },
		"unknown operation":        func(s *Start) { s.Operation = "fork" },
		"another mode":             func(s *Start) { s.Mode = "plan" },
		"no mode":                  func(s *Start) { s.Mode = "" },
		"session not canonical":    func(s *Start) { s.Session = "11111111-2222-4333-8444-55555555555A" },
		"session missing":          func(s *Start) { s.Session = "" },
		"relative folder":          func(s *Start) { s.Folder = "project" },
		"unclean folder":           func(s *Start) { s.Folder = "/home/u/../x" },
		"model like a flag":        func(s *Start) { s.Model = "--dangerously-skip-permissions" },
		"stock text like a flag":   func(s *Start) { s.StockText = "-p" },
		"no stock text":            func(s *Start) { s.StockText = "" },
		"stock text with NUL":      func(s *Start) { s.StockText = "a\x00b" },
	} {
		s := testStart(Create, SnapshotDefault)
		change(&s)
		if _, err := Command("/home/u", s); !errors.Is(err, ErrStart) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Command("home/u", testStart(Create, SnapshotDefault)); !errors.Is(err, ErrStart) {
		t.Errorf("relative home: %v", err)
	}
}

func TestNewSession(t *testing.T) {
	v4 := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	a, err := NewSession()
	b, err2 := NewSession()
	if err != nil || err2 != nil || !v4.MatchString(a) || a == b || !validUUID(a) {
		t.Fatalf("%q %q %v %v", a, b, err, err2)
	}
}
