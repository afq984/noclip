package escape

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
)

// A boxed program finds noclip-msg by name on its PATH, and the folder of the
// hub's socket, which the box's journals are in already.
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
	script := fmt.Sprintf(`command -v noclip-msg; noclip-msg send starter </dev/null; echo $?
test -d %[1]s && test -r %[1]s && echo socket-folder`, "/run/noclip/state")
	p, err := b.Start(ctx, 1, client.Command{Args: []string{"/bin/sh", "-c", script},
		Env: []string{"PATH=" + launch.ProgramsDir + ":/usr/bin:/bin"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := string(readAll(t, ctx, b, p, "stdout", 0))
	if want := launch.ProgramsDir + "/noclip-msg\n2\nsocket-folder\n"; out != want {
		t.Fatalf("%q", out)
	}
	if errs := string(readAll(t, ctx, b, p, "stderr", 0)); !strings.Contains(errs, "aren't available here") {
		t.Errorf("%q", errs)
	}
}
