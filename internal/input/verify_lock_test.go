package input

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/proto"
	"io"
	"os"
	"os/exec"
	"testing"
)

func TestVerifyHeldTerminalLock(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "existing transcript", true: "pending transcript"}[missing], func(t *testing.T) {
			s, _, path := setup(t)
			if missing {
				if e := os.Remove(path); e != nil {
					t.Fatal(e)
				}
			}
			u, e := lock(context.Background(), s.Socket, "t")
			if e != nil {
				t.Fatal(e)
			}
			defer func() { u() }()
			p := coordapi.VerifyParams{Terminal: "t", Conv: coordapi.Conversation{Key: "claude/" + sessionID}, Sha: coordapi.TextSha("hello")}
			_, e = s.Verify(context.Background(), p)
			var api *proto.Error
			if !errors.As(e, &api) || api.Code != "in_progress" {
				t.Fatalf("orphaned send must not be reported absent: %v", e)
			}
			u()
			u = func() {}
			if e = os.WriteFile(path, []byte(`{"type":"user","message":{"content":"hello"}}`+"\n"), 0600); e != nil {
				t.Fatal(e)
			}
			out, e := s.Verify(context.Background(), p)
			if e != nil || !out.Found {
				t.Fatal(out, e)
			}
		})
	}
}

// A second coordinator process must see the flock held by the orphan, including
// when the prompt appears only after its channel closes.
func TestVerifyOrphanProcess(t *testing.T) {
	if os.Getenv("COORD_VERIFY_LOCK_CHILD") == "1" {
		u, e := lock(context.Background(), "socket", "t")
		if e != nil {
			t.Fatal(e)
		}
		defer u()
		fmt.Println("locked")
		io.Copy(io.Discard, os.Stdin)
		if e = os.WriteFile(os.Getenv("COORD_VERIFY_PROMPT"), []byte(`{"type":"user","message":{"content":"hello"}}`+"\n"), 0600); e != nil {
			t.Fatal(e)
		}
		return
	}
	s, _, path := setup(t)
	bin, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command(bin, "-test.run=^TestVerifyOrphanProcess$")
	cmd.Env = append(os.Environ(), "COORD_VERIFY_LOCK_CHILD=1", "COORD_VERIFY_PROMPT="+path)
	in, e := cmd.StdinPipe()
	if e != nil {
		t.Fatal(e)
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	waited := false
	t.Cleanup(func() {
		in.Close()
		if !waited {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	line, e := bufio.NewReader(out).ReadString('\n')
	if e != nil || line != "locked\n" {
		t.Fatal(line, e)
	}
	p := coordapi.VerifyParams{Terminal: "t", Conv: coordapi.Conversation{Key: "claude/" + sessionID}, Sha: coordapi.TextSha("hello")}
	_, e = s.Verify(context.Background(), p)
	var api *proto.Error
	if !errors.As(e, &api) || api.Code != "in_progress" {
		t.Fatal("returned absence while orphan held lock", e)
	}
	in.Close()
	if e = cmd.Wait(); e != nil {
		t.Fatal(e)
	}
	waited = true
	result, e := s.Verify(context.Background(), p)
	if e != nil || !result.Found {
		t.Fatal(result, e)
	}
}
