package claude

import (
	"errors"
	"strings"
	"testing"
)

func TestLineID(t *testing.T) {
	// The golden vectors in docs/design/adapter-claude.md.
	for _, c := range []struct{ box, source, key, id string }{
		{"b-0123456789abcdef", "device:d-1", "k-1", "d2ae018c-2008-5e33-846d-34e9d6734ae1"},
		{"b-0123456789abcdef", "hub", "init:j-0123456789abcdef", "6ecd3fae-aa63-562b-8125-2e95cd4f28f3"},
	} {
		if got := LineID(c.box, c.source, c.key); got != c.id {
			t.Errorf("LineID(%q, %q, %q) = %s, want %s", c.box, c.source, c.key, got, c.id)
		}
	}
	// Netstrings keep part boundaries: moving a byte between parts changes the ID.
	if LineID("b", "s:1", "k") == LineID("b", "s", ":1k") || LineID("b", "s", "k") == LineID("b", "s", "k ") {
		t.Error("ambiguous line ID")
	}
}

func TestLines(t *testing.T) {
	const id = "d2ae018c-2008-5e33-846d-34e9d6734ae1"
	check := func(name string, l Line, err error, want string) {
		t.Helper()
		if err != nil || l.ID != id || string(l.Bytes) != want {
			t.Errorf("%s: %v\n got %s\nwant %s", name, err, l.Bytes, want)
		}
	}
	l, err := InitializeLine(id)
	check("initialize", l, err, `{"request":{"subtype":"initialize"},"request_id":"`+id+`","type":"control_request"}`+"\n")
	l, err = InterruptLine(id, false)
	check("interrupt", l, err, `{"request":{"subtype":"interrupt"},"request_id":"`+id+`","type":"control_request"}`+"\n")
	l, err = InterruptLine(id, true)
	check("stop now", l, err, `{"request":{"cancel_queued":true,"subtype":"interrupt"},"request_id":"`+id+`","type":"control_request"}`+"\n")
	l, err = PromptLine(id, []Block{{Text: "a <b> & \"c\"\n"}, {MediaType: "image/png", Data: []byte{1, 2, 3}}})
	check("prompt", l, err, `{"message":{"content":[{"text":"a <b> & \"c\"\n","type":"text"},`+
		`{"source":{"data":"AQID","media_type":"image/png","type":"base64"},"type":"image"}],"role":"user"},"parent_tool_use_id":null,"session_id":"","type":"user","uuid":"`+id+`"}`+"\n")

	for kind, want := range map[string]string{
		"models ": `{"subtype":"list_models"}`, "settings ": `{"subtype":"get_settings"}`,
		"model m[1]": `{"model":"m[1]","subtype":"set_model"}`, "effort low": `{"settings":{"effortLevel":"low"},"subtype":"apply_flag_settings"}`,
	} {
		kind, to, _ := strings.Cut(kind, " ")
		l, err := ModelLine(id, kind, to)
		check(kind, l, err, `{"request":`+want+`,"request_id":"`+id+`","type":"control_request"}`+"\n")
	}
	for _, bad := range [][2]string{{"model", ""}, {"effort", ""}, {"model", "-m"}, {"model", "a\nb"}, {"models", "m"}, {"mode", "plan"}} {
		if _, err := ModelLine(id, bad[0], bad[1]); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}

	for name, blocks := range map[string][]Block{
		"no blocks":          nil,
		"empty text":         {{}},
		"invalid UTF-8":      {{Text: "\xff"}},
		"unknown media":      {{MediaType: "image/tiff", Data: []byte{1}}},
		"image without data": {{MediaType: "image/png"}},
		"text and image":     {{Text: "a", MediaType: "image/png", Data: []byte{1}}},
	} {
		if _, err := PromptLine(id, blocks); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := InitializeLine("not-a-uuid"); err == nil {
		t.Error("accepted a bad ID")
	}
}

func TestSupports(t *testing.T) {
	for _, k := range []string{"initialize", "prompt", "interrupt", "answer", "models", "settings", "context", "model", "effort"} {
		if err := Supports(k); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	// Deferred to the second slice: login refreshes, and other changes during a session.
	for _, k := range []string{"login", "mode", "withdraw"} {
		if err := Supports(k); !errors.Is(err, ErrDeferred) {
			t.Errorf("%s: %v", k, err)
		}
	}
	if err := Supports("other"); err == nil || errors.Is(err, ErrDeferred) {
		t.Errorf("unknown kind: %v", err)
	}
}
