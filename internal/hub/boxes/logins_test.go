package boxes

import (
	"bytes"
	"context"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/creds"
	"github.com/afq984/noclip/internal/box/wire"
)

// attachBox is a box that answers one attach: with refused, or else by
// reading as much as input and saying says.
func attachBox(t *testing.T, can []string, refused, input, says string) (*router, <-chan []byte) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "login-")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "box.sock")
	l, err := net.Listen("unix", path)
	check(t, err)
	t.Cleanup(func() { l.Close() })
	got := make(chan []byte, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var q wire.Request
		if wire.Write(c, wire.Hello{Version: wire.Version, Instance: testInstance("i"), Can: can}) != nil ||
			wire.Read(c, &wire.Hello{}) != nil || wire.Read(c, &q) != nil || q.Op != "attach" {
			return
		}
		if refused != "" {
			wire.Write(c, wire.Reply{Error: refused})
			return
		}
		if wire.Write(c, wire.Reply{Outcome: "accepted"}) != nil {
			return
		}
		data := make([]byte, len(input))
		if _, err := io.ReadFull(c, data); err != nil {
			return
		}
		got <- data
		io.WriteString(c, says)
	}()
	r := &router{client: client.New(path, ""), ctx: t.Context(), active: map[chan struct{}]struct{}{}}
	r.local.id = "box"
	t.Cleanup(func() { r.client.Close() })
	return r, got
}

// What the box says is believed only as one of two words, and nothing of it
// is logged.
func TestPutLogin(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	can := []string{wire.CanAttach}
	login := creds.Login{Files: []creds.File{{Path: ".claude/.credentials.json", Data: []byte("made-up-login")}}}
	for _, tc := range []struct {
		name, refused, says, want string
		can                       []string
	}{
		{"copied", "", "copied\n", LoginCopied, can},
		{"failed", "", "failed\n", LoginFailed, can},
		{"nothing said", "", "", LoginUnknown, can},
		{"something else", "", "made-up-login copied\n", LoginUnknown, can},
		{"busy", wire.AttachBusy, "", LoginFailed, can},
		{"old box", "", "", LoginRestart, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, got := attachBox(t, tc.can, tc.refused, "made-up-login", tc.says)
			if result := r.putLogin(context.Background(), login); result != tc.want {
				t.Fatalf("%s, not %s", result, tc.want)
			}
			if tc.says != "" && string(<-got) != "made-up-login" {
				t.Fatal("the box didn't get the login")
			}
		})
	}
	if strings.Contains(logged.String(), "made-up-login") {
		t.Fatal("the login was logged:", logged.String())
	}
}
