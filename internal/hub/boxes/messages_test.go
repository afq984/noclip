package boxes

import (
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/msgwire"
)

func TestRunToken(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	token := RunToken(key, "j-abc")
	if job, ok := TokenRun(key, token); !ok || job != "j-abc" {
		t.Fatal(token, job, ok)
	}
	for _, bad := range []string{"", "j-abc", "j-abc.", token + "x", token[:len(token)-1], "j-abd" + token[5:],
		strings.Replace(token, ".", "..", 1), RunToken([]byte("another key"), "j-abc")} {
		if job, ok := TokenRun(key, bad); ok {
			t.Errorf("%q gives %q", bad, job)
		}
	}
	if _, ok := TokenRun(nil, RunToken(nil, "j-abc")); ok {
		t.Error("a token without a key")
	}
}

// Only the host box gets the socket, the token and the text that tells of them.
func TestMessagingByBox(t *testing.T) {
	key := []byte("key")
	m := messaging{key, "/home/u/.local/share"}
	env := m.env("host", "j-1", "/home/u/.local/state/noclip")
	want := []string{"NOCLIP_MSG_SOCKET=/home/u/.local/state/noclip/boxes/host/msg.sock", "NOCLIP_MSG_TOKEN=" + RunToken(key, "j-1")}
	if !slices.Equal(env, want) {
		t.Errorf("%q", env)
	}
	want = []string{"NOCLIP_MSG_SOCKET=/run/noclip/state/msg.sock", "NOCLIP_MSG_TOKEN=" + RunToken(key, "j-1")}
	if env := m.env("b-1", "j-1", "/s"); !slices.Equal(env, want) {
		t.Errorf("a box got %q", env)
	}
	if env := (messaging{}).env("host", "j-1", "/s"); env != nil {
		t.Errorf("no key, but %q", env)
	}
	if m.programs("b-1") != launch.ProgramsDir || m.programs("host") != "/home/u/.local/share/noclip/box-programs" {
		t.Error(m.programs("b-1"), m.programs("host"))
	}
	for _, box := range []string{"host", "b-1"} {
		s := start{startKey: startKey{Box: box, Job: "j-1"}, startIntent: attachIntent(), Session: firstLine}
		cmd, err := claudeCommand("/home/u", &s, m, "/state")
		check(t, err)
		token := msgwire.TokenEnv + "=" + RunToken(key, "j-1")
		if !slices.Contains(cmd.Env, token) {
			t.Errorf("%s: env %q", box, cmd.Env)
		}
		told := strings.Contains(strings.Join(cmd.Args, " "), "noclip-api list")
		if s.StockVersion != 2 || !told {
			t.Errorf("%s: version %d, %q", box, s.StockVersion, cmd.Args)
		}
		// Only an agent that another one started has a starter to tell.
		for starter, reports := range map[string]bool{"": false, "a-1": true} {
			c := start{startKey: startKey{Box: box, Job: "j-1"}, startIntent: attachIntent(), Session: firstLine, Starter: starter}
			cmd, err := claudeCommand("/home/u", &c, m, "/state")
			check(t, err)
			if said := strings.Contains(strings.Join(cmd.Args, " "), "Your starter gets your last message"); said != reports {
				t.Errorf("%s, started by %q: %q", box, starter, cmd.Args)
			}
		}
		// A resume keeps its origin's version.
		s.Operation = "resume"
		again, err := claudeCommand("/home/u", &s, m, "/state")
		check(t, err)
		if s.StockVersion != 2 || !strings.Contains(strings.Join(again.Args, " "), "noclip-api list") {
			t.Errorf("%s resumed: %q", box, again.Args)
		}
	}
}

// Every agent is told how the user gets to see a picture. Reading it first is of use only where the
// hub finds what was read.
func TestStockTextPicture(t *testing.T) {
	for _, harness := range []string{"claude", "codex", "agy"} {
		for _, box := range []string{launch.HostID, "b-one"} {
			for _, version := range []int64{1, 2} {
				want := " To show the user a picture, write ![what it shows](path)."
				if harness == "claude" && box == launch.HostID {
					want = " To show the user a picture, Read it, then write ![what it shows](path)."
				}
				s := start{startKey: startKey{Box: box}, startIntent: startIntent{Harness: harness}, Starter: "owner", StockVersion: version}
				if text := stockText(&s); !strings.HasSuffix(text, want) {
					t.Errorf("%s %s v%d: %q", harness, box, version, text)
				}
			}
		}
	}
}

// All three harnesses take this text. Version 1, which runs from before have,
// names no command beyond send and can't present a change.
func TestStockTextPresent(t *testing.T) {
	for _, harness := range []string{"claude", "codex", "agy"} {
		for _, box := range []string{launch.HostID, "b-one"} {
			s := start{startKey: startKey{Box: box}, startIntent: startIntent{Harness: harness}}
			for _, version := range []int64{1, 2} {
				s.StockVersion = version
				text := stockText(&s)
				for _, word := range []string{"noclip-api present --title", "--jj REV", "git diff", "OLD NEW", "--change"} {
					if strings.Contains(text, word) != (version == 2) {
						t.Fatalf("%s %s v%d: %q in %q", harness, box, version, word, text)
					}
				}
			}
		}
	}
}
