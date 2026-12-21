package claude

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"
)

// TestRegistryLive runs the registry helper beside the pinned CLI, in the
// sandbox TestCLIAcceptsLines uses: it reports the CLI's session while the CLI
// is idle, follows /clear to the new session, and reports nothing after the
// CLI exits.
func TestRegistryLive(t *testing.T) {
	if os.Getenv("NOCLIP_CLAUDE_INSIDE") != "1" {
		sandbox(t)
		return
	}
	loopbackOnly(t)
	api := httptest.NewServer(&stub{})
	defer api.Close()
	const home = "/home/probe"
	folder := home + "/registry"
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	session, err := NewSession()
	if err != nil {
		t.Fatal(err)
	}
	// scan runs the helper until it reports want, for up to two seconds: the
	// CLI updates its entry after the frames that announce the change.
	helper, err := RegistryCommand(home)
	if err != nil {
		t.Fatal(err)
	}
	scan := func(want ...string) {
		t.Helper()
		var got Registry
		var out []byte
		for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			cmd := exec.Command(helper.Args[0], helper.Args[1:]...)
			cmd.Env, cmd.Dir = helper.Env, helper.Dir
			out, err = cmd.Output()
			if err != nil {
				t.Fatalf("the helper: %v", err)
			}
			if got, err = ParseRegistry(out); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if got.Complete && slices.Equal(got.Holders, want) || time.Now().After(deadline) {
				break
			}
		}
		if !got.Complete || !slices.Equal(got.Holders, want) {
			t.Fatalf("the registry: %+v, want %q\n%s", got, want, out)
		}
	}
	scan() // before any CLI: no folder, or an empty one
	cmd, err := Command(home, Start{Operation: Create, Session: session, Folder: folder, Mode: ModeNoAsk, StockText: "Stock text j-r.", Snapshot: SnapshotDefault})
	if err != nil {
		t.Fatal(err)
	}
	c := startCLI(t, cmd, api.URL)
	init := must(t)(InitializeLine(LineID("b-0123456789abcdef", "hub", "init:j-r")))
	c.write(init)
	c.await(func(f frame) bool { return f.Type == "control_response" && f.Response.RequestID == init.ID })
	first := must(t)(PromptLine(LineID("b-0123456789abcdef", "device:d-1", "r-1"), []Block{{Text: "hello"}}))
	c.write(first)
	c.await(lifecycle(first.ID, "completed"))
	scan(session) // a live, idle holder

	clear := must(t)(PromptLine(LineID("b-0123456789abcdef", "device:d-1", "r-2"), []Block{{Text: "/clear"}}))
	c.write(clear)
	var moved string
	c.await(func(f frame) bool {
		if f.Type == "system" && f.Subtype == "init" && f.SessionID != session {
			moved = f.SessionID
		}
		return moved != "" && f.Type == "command_lifecycle" && f.CommandUUID == clear.ID && f.State == "completed"
	})
	scan(moved) // the entry follows /clear

	c.in.Close()
	for range c.frames {
	}
	scan() // the entry goes when the CLI exits
}
