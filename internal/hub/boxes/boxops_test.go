package boxes

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/testbin"
)

// opsAre has the test's boxes, which run on this computer, take noclip-ops from path.
func opsAre(t *testing.T, path string) {
	was, limit := opsProgram, opsTimeout
	opsProgram = path
	t.Cleanup(func() { opsProgram, opsTimeout = was, limit })
}

func TestBoxOps(t *testing.T) {
	f := newFleet(t, 1)
	check(t, f.m.SetRunning(t.Context(), f.ids[0], f.s, true))
	r := f.opened(t, f.ids[0])
	repo := filepath.Join(t.TempDir(), "repo")
	check(t, os.MkdirAll(filepath.Join(repo, ".git"), 0700))
	check(t, os.Mkdir(filepath.Join(repo, "src"), 0700))
	ask := func() (string, error) { return codex.Project.At(t.Context(), r.place(), filepath.Join(repo, "src")) }

	script := func(text string) {
		path := filepath.Join(t.TempDir(), "ops")
		check(t, os.WriteFile(path, []byte("#!/bin/sh\n"+text+"\n"), 0700))
		opsAre(t, path)
	}
	script("sleep 0.2; exec " + testbin.RequireBinary(t, "NOCLIP_OPS_BIN"))
	var all sync.WaitGroup
	for range 40 { // more at once than a box has places for
		all.Go(func() {
			if got, err := ask(); got != repo || err != nil {
				t.Errorf("%q, %v", got, err)
			}
		})
	}
	all.Wait()

	script("echo made-up >&2; exit 1")
	if got, err := ask(); got != "" || err == nil {
		t.Errorf("one that fails: %q, %v", got, err)
	}
	opsAre(t, "/nowhere/noclip-ops")
	var refused *client.ReplyError
	if got, err := ask(); got != "" || !errors.As(err, &refused) || refused.Message != wire.AttachNotFound {
		t.Errorf("none there: %q, %v", got, err)
	}
	script("exec sleep 60")
	opsTimeout = 200 * time.Millisecond
	for range 2 * opsAtOnce { // a place is free again after each
		begin := time.Now()
		if got, err := ask(); got != "" || !errors.Is(err, context.DeadlineExceeded) || time.Since(begin) > 5*time.Second {
			t.Fatalf("one that hangs: %q, %v after %v", got, err, time.Since(begin))
		}
	}
}

// A box from before attach is told apart from one that fails.
func TestBoxOpsOldBox(t *testing.T) {
	r, _ := attachBox(t, nil, "", "", "")
	r.ops = make(chan struct{}, 1)
	if got, err := codex.Project.At(t.Context(), r.place(), "/work"); got != "" || !errors.Is(err, client.ErrNoAttach) {
		t.Fatalf("%q, %v", got, err)
	}
}

// What a box says is an answer of the function's form, or an error without its text.
func TestBoxOpsSays(t *testing.T) {
	r, asked := attachBox(t, []string{wire.CanAttach}, "", `{"Name":"codex.project"`, "secret")
	r.home, r.ops = "/home/x", make(chan struct{}, 1)
	got, err := codex.Project.At(t.Context(), r.place(), "/work")
	if got != "" || err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("%q, %v", got, err)
	}
	<-asked
}
