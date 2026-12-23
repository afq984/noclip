package escape

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/msgwire"
)

// A boxed program finds noclip-msg by name on its PATH and reaches the hub's
// socket for its own box, in the folder that has the box's journals. That it
// reaches no other is in TestEscape's list of sockets.
func TestMsgInBox(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	msg, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("NOCLIP_MSG_BIN")))
	if err != nil {
		t.Fatal(err)
	}
	write(t, h.programs+"/noclip-msg", string(msg), 0700)
	rb := h.startReal(t, "msg", nil)
	ctx := testContext(t)
	b := rb.client(t, "")
	n := uint64(0)
	// inside runs a script in the box, as an agent's child.
	inside := func(script string, env ...string) (out, errs string) {
		t.Helper()
		n++
		p, err := b.Start(ctx, n, client.Command{Args: []string{"/bin/sh", "-c", "cd " + launch.StateDir + "; " + script},
			Env: append(env, "PATH="+launch.ProgramsDir+":/usr/bin:/bin")}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return string(readAll(t, ctx, b, p, "stdout", 0)), string(readAll(t, ctx, b, p, "stderr", 0))
	}
	out, errs := inside("command -v noclip-msg; noclip-msg list; echo $?")
	if out != launch.ProgramsDir+"/noclip-msg\n2\n" || !strings.Contains(errs, "aren't available here") {
		t.Fatalf("%q %q", out, errs)
	}

	// The hub listens for each box, and says which socket was asked.
	serve := func(box string) (*net.UnixListener, error) {
		l, err := boxes.ListenMessages(h.state, box)
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				bufio.NewReader(c).ReadBytes('\n')
				fmt.Fprintf(c, `{"ok":true,"agents":[{"agent":"a-1","name":"socket of %s","state":"idle"}]}`+"\n", box)
				c.Close()
			}
		}()
		return l, nil
	}
	reaches := func(box string) {
		t.Helper()
		out, errs := inside("noclip-msg list", msgwire.SocketEnv+"="+msgwire.BoxSocket, msgwire.TokenEnv+"=x")
		if out != "a-1  socket of "+box+"  idle\n" {
			t.Fatalf("%q %q", out, errs)
		}
	}
	for _, box := range []string{"other", "host"} {
		if err := os.MkdirAll(h.state+"/boxes/"+box, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := serve(box); err != nil {
			t.Fatal(err)
		}
	}
	l, err := serve("msg")
	if err != nil {
		t.Fatal(err)
	}
	reaches("msg")

	// Whatever the box puts in its socket's place, the hub changes nothing outside
	// the box's folder, and others' sockets go on.
	db, other := h.state+"/hub.db", h.state+"/boxes/other/msg.sock"
	for _, c := range []struct {
		script  string
		refused bool
	}{{"rm msg.sock", false}, {"ln -sf " + db + " msg.sock", false}, {"ln -sf " + other + " msg.sock", false},
		{"rm msg.sock; echo mine >msg.sock", false}, {"rm msg.sock; mkdir msg.sock", true}, {"rmdir msg.sock", false}, {"chmod 755 .", true}} {
		if out, errs := inside(c.script); out+errs != "" {
			t.Fatal(c.script, out, errs)
		}
		l.Close()
		next, err := serve("msg")
		if (err != nil) != c.refused {
			t.Fatal(c.script, err)
		}
		if err == nil {
			l = next
			reaches("msg")
		}
		if got, err := os.ReadFile(db); err != nil || string(got) != "hub database" {
			t.Fatal(c.script, string(got), err)
		}
		conn, err := net.Dial("unix", other)
		if err != nil {
			t.Fatal(c.script, err)
		}
		conn.Close()
	}
}
