package screen_test

import (
	"encoding/json"
	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"strings"
	"testing"
)

func TestANSIAndText(t *testing.T) {
	ansi := "\x1b]0;secret title\a\x1bPdiscarded\x1b\\\x1b[2J\x1b[1;2;3;4;7;9;31mred\x1b[0m \x1b[38;5;202;48;2;1;2;3m色\x1b[0m\nkey=sk-abcdefghijkl\x1b[32mmnopqrstuvwxyz\x1b[0m"
	v := screen.Convert("t", ansi, profile.For("generic"), false)
	if got := strings.Join(v.Text, "\n"); got != "red 色\nkey=sk-abcdefghijklmnopqrstuvwxyz" {
		t.Fatal(got)
	}
	style := v.Frame.Styles[1]
	if !style.Bold || !style.Dim || !style.Italic || !style.Underline || !style.Reverse || !style.Strike || style.FG != "1" {
		t.Fatal(style)
	}
	b, _ := json.Marshal(v.Frame)
	if strings.Contains(string(b), "secret title") || strings.Contains(string(b), "discarded") {
		t.Fatal("OSC title or DCS payload reached the frame", string(b))
	}
	if !strings.Contains(string(b), "sk-abcdefghijkl") {
		t.Fatal("text changed", string(b))
	}
	changed := screen.Convert("t", strings.Replace(ansi, ";31m", ";32m", 1), profile.For("generic"), false)
	if changed.Frame.Hash == v.Frame.Hash || changed.Frame.Stable != v.Frame.Stable {
		t.Fatal("color hashing")
	}
	for _, v := range []struct {
		r    rune
		want int
	}{{'a', 1}, {'界', 2}, {'🙂', 2}, {'\u0301', 0}, {'\u200d', 0}} {
		if screen.Width(v.r) != v.want {
			t.Fatal(v)
		}
	}
}
func TestTrailingBackgroundPreserved(t *testing.T) {
	a := screen.Convert("t", "text\x1b[41m    ", profile.For("generic"), false)
	b := screen.Convert("t", "text\x1b[42m    ", profile.For("generic"), false)
	if a.Frame.Hash == b.Frame.Hash || a.Frame.Stable != b.Frame.Stable {
		t.Fatal("background-only change lost")
	}
	runs := a.Frame.Lines[0]
	if runs[len(runs)-1].Text != "    " {
		t.Fatal(runs)
	}
}
func TestC1AndColonSGR(t *testing.T) {
	v := screen.Convert("t", "a\u009dsecret title\u009cb\x1b[38:2::1:2:3;4:3mc", profile.For("generic"), false)
	if strings.Join(v.Text, "") != "abc" {
		t.Fatal(v.Text)
	}
	style := v.Frame.Styles[len(v.Frame.Styles)-1]
	if style.FG != "#010203" || !style.Underline || style.Italic {
		t.Fatal(style)
	}
}

// Token-shaped text is shown as it is: in frame lines, in the parsed dialog, and
// in the content used to match an approval.
func TestSecretShapedTextPassesThrough(t *testing.T) {
	token := "sk-" + strings.Repeat("abcdefghij", 4)
	rule := strings.Repeat("─", 49)
	dashed := strings.Repeat("╌", 49)
	ansi := rule + "\nBash command\n\n" + dashed + "\n  curl -H 'x-api-key: " + token + "' https://example.test\n" + dashed + "\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel"
	v := screen.Convert("t", ansi, profile.For("claude"), false)
	if got := frameText(v); !strings.Contains(got, token) {
		t.Fatal("frame lines changed the token:", got)
	}
	d := v.Frame.Analysis.Dialog
	if d == nil || !d.Parsed {
		t.Fatal("dialog not parsed", d)
	}
	if !strings.Contains(d.Subject, token) {
		t.Fatal("dialog subject changed the token:", d.Subject)
	}
	if d.ApprovalMatch == nil || !strings.Contains(strings.Join(d.ApprovalMatch.Lines, "\n"), token) {
		t.Fatal("approval match lacks the token:", d.ApprovalMatch)
	}
	// The hook input matches the screen only with the same token.
	hook := func(token string) agentwire.AskOpen {
		open := agentwire.AskOpen{Tool: agentwire.Tool{Kind: "bash"}}
		open.Input, _ = json.Marshal(map[string]string{"command": "curl -H 'x-api-key: " + token + "' https://example.test"})
		return open
	}
	if !coordapi.MatchesToolApproval(d.ApprovalMatch, hook(token)) {
		t.Fatal("identical token did not match:", d.ApprovalMatch)
	}
	if coordapi.MatchesToolApproval(d.ApprovalMatch, hook(token[:len(token)-1]+"x")) {
		t.Fatal("token differing in its last character matched:", d.ApprovalMatch)
	}
}
