package screen_test

import (
	"encoding/json"
	"github.com/afq984/noclip/internal/screen"
	"github.com/afq984/noclip/internal/screen/profile"
	"strings"
	"testing"
)

func TestANSIAndMask(t *testing.T) {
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
	if strings.Contains(string(b), "abcdefghijkl") || strings.Contains(string(b), "secret title") || strings.Contains(string(b), "discarded") {
		t.Fatal("unredacted frame", string(b))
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
func TestWrappedSecrets(t *testing.T) {
	v := screen.Convert("t", "sk-abcdefghijklmnopqrstuv\nwxyz1234567890", profile.For("generic"), false)
	b, _ := json.Marshal(v.Frame)
	if strings.Contains(string(b), "wxyz") || strings.Contains(string(b), "abcdef") {
		t.Fatal("wrapped key leaked", string(b))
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
func TestDialogWrappedSecretNeverLeaves(t *testing.T) {
	ansi := "─────────────────────────\nBash command\nsk-abcdefghijklmnopqrstuv\nwxyz1234567890\nDo you want to proceed?\n❯ 1. Yes\n  2. No\nEsc to cancel"
	v := screen.Convert("t", ansi, profile.For("claude"), false)
	if v.Frame.Analysis.Dialog == nil {
		t.Fatal("no dialog")
	}
	b, _ := json.Marshal(v.Frame)
	if strings.Contains(string(b), "wxyz") || strings.Contains(string(b), "abcdefghijkl") {
		t.Fatal("dialog leaked wrapped secret", string(b))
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
