package adapter

import (
	"encoding/json"
	"testing"
)

func TestLineID(t *testing.T) {
	// Pin the golden vectors from docs/design/adapter-claude.md: LineID must keep
	// hashing the exact "noclip-claude-line/1" prefix so saved IDs never change.
	for _, c := range []struct{ box, source, key, want string }{
		{"b-0123456789abcdef", "device:d-1", "k-1", "d2ae018c-2008-5e33-846d-34e9d6734ae1"},
		{"b-0123456789abcdef", "hub", "init:j-0123456789abcdef", "6ecd3fae-aa63-562b-8125-2e95cd4f28f3"},
	} {
		if got := LineID(c.box, c.source, c.key); got != c.want {
			t.Errorf("LineID(%q, %q, %q) = %s, want %s", c.box, c.source, c.key, got, c.want)
		}
	}
	// Netstrings keep part boundaries: moving a byte between parts changes the ID.
	if LineID("b", "s:1", "k") == LineID("b", "s", ":1k") || LineID("b", "s", "k") == LineID("b", "s", "k ") {
		t.Error("ambiguous line ID")
	}
}

func TestModelIs(t *testing.T) {
	alias := Model{Value: "default", Resolved: "big-1", Name: "Big 1.0"}
	if !alias.Is("big-1") || alias.Is("default") || alias.Is("") {
		t.Errorf("alias.Is unexpected: %+v", alias)
	}
	plain := Model{Value: "small-1", Name: "Small"}
	if !plain.Is("small-1") || plain.Is("other") || plain.Is("") {
		t.Errorf("plain.Is unexpected: %+v", plain)
	}
	b, err := json.Marshal(plain)
	if err != nil || string(b) != `{"value":"small-1","name":"Small"}` {
		t.Errorf("Marshal(plain) = %s, %v", b, err)
	}
}

func TestSlashCommandUnmarshal(t *testing.T) {
	var got []SlashCommand
	err := json.Unmarshal([]byte(`["compact",{"name":"ship","hint":"[where]","description":"Ship it","aliases":["go"],"own":true}]`), &got)
	if s, _ := json.Marshal(got); err != nil || string(s) != `[{"name":"compact"},{"name":"ship","hint":"[where]","description":"Ship it","aliases":["go"],"own":true}]` {
		t.Errorf("%s %v", s, err)
	}
}

func TestSentinelErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{ErrNoFile, "claude: the session has no file"},
		{ErrOtherFile, "claude: the session's file was replaced"},
		{ErrReplaced, "claude: the conversation was numbered anew"},
	} {
		if got := tc.err.Error(); got != tc.want {
			t.Errorf("error text = %q, want %q", got, tc.want)
		}
	}
}
