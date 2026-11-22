package sendq_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/transport"
)

func TestVerificationOrphanProcess(t *testing.T) {
	if path := os.Getenv("NOCLIP_VERIFY_LOCK_CHILD"); path != "" {
		f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if e != nil {
			t.Fatal(e)
		}
		defer f.Close()
		if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); e != nil {
			t.Fatal(e)
		}
		defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		fmt.Println("locked")
		io.Copy(io.Discard, os.Stdin)
		if e = os.WriteFile(os.Getenv("NOCLIP_VERIFY_TRANSCRIPT"), []byte(`{"type":"user","message":{"content":"private test prompt"}}`+"\n"), 0600); e != nil {
			t.Fatal(e)
		}
		return
	}
	if runtime.GOOS != "linux" {
		t.Skip("Linux terminal flock")
	}
	home, e := os.MkdirTemp("/tmp", "hv")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(home)
	socket := filepath.Join(home, "absent.sock")
	terminal := "t1"
	sum := sha256.Sum256([]byte(socket + terminal))
	lockDir := filepath.Join(home, "run/noclip/locks")
	if e = os.MkdirAll(lockDir, 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(home, ".claude/projects/p/11111111-1111-1111-1111-111111111111.jsonl")
	if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, []byte("{}\n"), 0600); e != nil {
		t.Fatal(e)
	}
	lockPath := filepath.Join(lockDir, fmt.Sprintf("term-%x.lock", sum[:8]))
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	child := exec.Command(exe, "-test.run=^TestVerificationOrphanProcess$")
	child.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "NOCLIP_VERIFY_LOCK_CHILD=" + lockPath, "NOCLIP_VERIFY_TRANSCRIPT=" + path}
	in, e := child.StdinPipe()
	if e != nil {
		t.Fatal(e)
	}
	out, e := child.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	if e = child.Start(); e != nil {
		t.Fatal(e)
	}
	waited := false
	defer func() {
		in.Close()
		if !waited {
			child.Process.Kill()
			child.Wait()
		}
	}()
	if line, e := bufio.NewReader(out).ReadString('\n'); e != nil || line != "locked\n" {
		t.Fatal(line, e)
	}
	binary := os.Getenv("NOCLIP_COORD_BIN")
	if binary != "" && !filepath.IsAbs(binary) && os.Getenv("TEST_SRCDIR") != "" {
		binary = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), binary)
	}
	if binary == "" {
		binary = filepath.Join(home, "coord")
		build := exec.Command("go", "build", "-buildvcs=false", "-o", binary, "../../../cmd/coord")
		if b, e := build.CombinedOutput(); e != nil {
			t.Fatalf("build coordinator: %v %s", e, b)
		}
	}
	cfg := transport.Config{Binary: binary, Args: []string{"--herdr-socket", socket}, Prefix: []string{"/usr/bin/env", "-i", "HOME=" + home, "PATH=/usr/bin:/bin", "XDG_RUNTIME_DIR=" + filepath.Join(home, "run"), "/bin/sh", "-c"}}
	old, _, e := transport.Connect(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	old.Close()
	replacement, _, e := transport.Connect(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer replacement.Close()
	f := setup(t, "idle")
	f.a.Conv.Key = "claude/11111111-1111-1111-1111-111111111111"
	if e = f.st.Observe(ctx, f.a); e != nil {
		t.Fatal(e)
	}
	r := request("real-orphan-01")
	r.Aim["conv"] = f.a.Conv.Key
	f.f.Handler = func(context.Context, string, any, any) error { return transport.ErrDisconnected }
	submit(t, f, f.device, r)
	wait(t, f, f.device, r.RID, "done")
	f.f.Handler = replacement.Call
	waits := 0
	wait := f.q.VerifyWait
	f.q.VerifyWait = func(ctx context.Context, d time.Duration) error {
		waits++
		s, _ := f.q.Query(ctx, f.device, r.RID)
		if s.Outcome != "unknown" {
			t.Fatal("orphan reported absent", s)
		}
		retry := r
		retry.RID = "real-duplicate"
		if _, e := f.q.Submit(ctx, f.device, retry); e == nil || e.Error() != "verification_pending" {
			t.Fatal("duplicate not gated", e)
		}
		if waits == 2 {
			in.Close()
			if e := child.Wait(); e != nil {
				t.Fatal(e)
			}
			waited = true
		}
		return wait(ctx, d)
	}
	if e = f.q.Reconcile(ctx, "local"); e != nil {
		t.Fatal(e)
	}
	s, _ := f.q.Query(ctx, f.device, r.RID)
	if waits != 2 || s.Outcome != "delivered" || s.PromptID != "0:0" || f.f.Count("input.send") != 1 {
		t.Fatal(s, waits)
	}
}
