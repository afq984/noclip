package boxes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/hub/boxes/folder"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/testbin"
)

// opsAre has the test's boxes, which run on this computer, take noclip-ops from path.
func opsAre(t *testing.T, path string) {
	was, limit := opsProgram, opsTimeout
	opsProgram = path
	t.Cleanup(func() { opsProgram, opsTimeout = was, limit })
}

// codexPlaces runs a test with Codex on the host, and in a box. It gets the open one's ID, and where
// the file of a thread is. A box's home has the path of the user's, and there the user has a file of
// the same name, which says other things.
func codexPlaces(t *testing.T, test func(t *testing.T, f *fleet, id string, rollout func(thread string) string)) {
	path := func(t *testing.T, home, thread string) string {
		dir := filepath.Join(home, ".codex/sessions/2026/12/26")
		check(t, os.MkdirAll(dir, 0700))
		return filepath.Join(dir, "rollout-2026-12-26T00-00-00-"+thread+".jsonl")
	}
	t.Run("host", func(t *testing.T) {
		withCodex(t)
		f := hostFleet(t)
		test(t, f, launch.HostID, func(thread string) string { return path(t, f.s.Home, thread) })
	})
	t.Run("box", func(t *testing.T) {
		withCodex(t)
		was := harnesses
		t.Cleanup(func() { harnesses = was })
		harnesses = slices.Clone(was)
		harnesses[slices.IndexFunc(was, func(h Harness) bool { return h.Kind == "codex" })].Places = []string{"host", "box"}
		f, inside := newFleet(t, 1), t.TempDir()
		check(t, os.Rename(filepath.Join(f.s.Home, ".codex"), filepath.Join(inside, ".codex"))) // the login
		check(t, os.MkdirAll(filepath.Join(inside, ".local/bin"), 0700))
		check(t, os.Symlink(filepath.Join(f.s.Home, ".local/bin/codex"), filepath.Join(inside, ".local/bin/codex")))
		// The boxes here see this computer's files: what's asked of the home is done in inside.
		script := filepath.Join(t.TempDir(), "ops")
		check(t, os.WriteFile(script, fmt.Appendf(nil, "#!/bin/sh\nread -r asked\nprintf '%%s\\n' \"$asked\" | sed 's|\"Home\":\"%s\"|\"Home\":\"%s\"|' | '%s'\n",
			f.s.Home, inside, opsProgram), 0700))
		opsAre(t, script)
		check(t, f.m.SetRunning(t.Context(), f.ids[0], f.s, true))
		f.opened(t, f.ids[0])
		test(t, f, f.ids[0], func(thread string) string {
			check(t, os.WriteFile(path(t, f.s.Home, thread), []byte(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"one"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"To the user alone."}]}}
`), 0600))
			return path(t, inside, thread)
		})
	})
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

	// Another hub's is there while this one can't put its own.
	marked := filepath.Join(t.TempDir(), "asked")
	script("touch " + marked + "; exec " + testbin.RequireBinary(t, "NOCLIP_OPS_BIN"))
	full := errors.New("full disk")
	r.programs = func() error { return full }
	if got, err := ask(); got != "" || !errors.Is(err, full) {
		t.Errorf("another hub's program: %q, %v", got, err)
	}
	if _, err := os.Stat(marked); !errors.Is(err, os.ErrNotExist) {
		t.Error("another hub's program ran", err)
	}
	full = nil
	if got, err := ask(); got != repo || err != nil {
		t.Errorf("once its own is there: %q, %v", got, err)
	}

	script("head -c 70000 /dev/zero | tr '\\0' ' '; exec " + testbin.RequireBinary(t, "NOCLIP_OPS_BIN"))
	if got, err := ask(); got != "" || err == nil {
		t.Errorf("a long answer to a small question: %q, %v", got, err)
	}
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

func TestListBoxFolder(t *testing.T) {
	f := newFleet(t, 1)
	check(t, f.m.SetRunning(t.Context(), f.ids[0], f.s, true))
	f.opened(t, f.ids[0])
	opsAre(t, testbin.RequireBinary(t, "NOCLIP_OPS_BIN"))
	dir := t.TempDir()
	check(t, os.Mkdir(filepath.Join(dir, "sub"), 0700))
	check(t, os.WriteFile(filepath.Join(dir, "a"), []byte("abc"), 0600))
	list := func(box, path string) (folder.Page, error) {
		return f.m.ListFolder(t.Context(), box, folder.Query{Folder: path, Files: true})
	}
	page, err := list(f.ids[0], dir)
	if err != nil || page.Path == "" || len(page.Rows) != 2 || page.Rows[0].Name != "sub" || page.Rows[1].Name != "a" || *page.Rows[1].Size != 3 {
		t.Fatalf("%+v, %v", page, err)
	}
	var refused *FolderError
	if _, err := list(f.ids[0], filepath.Join(dir, "none")); !errors.As(err, &refused) || refused.Why != "missing" {
		t.Fatal(err)
	}
	// A page can be long: more than a function's answer may be unless it says so.
	long := t.TempDir()
	target := filepath.Join(t.TempDir(), strings.Repeat("t", 250), strings.Repeat("u", 250))
	check(t, os.MkdirAll(target, 0700))
	for i := range folder.PageRows {
		name := fmt.Sprintf("%03d%s", i, strings.Repeat("n", 247))
		check(t, os.Symlink(target, filepath.Join(long, name)))
	}
	page, err = list(f.ids[0], long)
	if err != nil || len(page.Rows) != folder.PageRows {
		t.Fatalf("%d rows, %v", len(page.Rows), err)
	}
	if said, err := json.Marshal(page); err != nil || len(said) < 100<<10 {
		t.Fatal(len(said), err)
	}
	// Host's folders aren't listed this way: nothing would be kept out of the listing.
	if _, err := list(launch.HostID, dir); !errors.Is(err, ErrNotOpen) {
		t.Fatal(err)
	}
	for _, said := range []string{`{"A":{"Page":{"folder":"/x","rows":[{"name":"../up"}]}}}`,
		`{"A":{"Page":{"folder":"/x","path":"not/absolute"}}}`, `{"A":{"Page":{"folder":"/x","rows":[]}}}`,
		`{"A":{"Page":{"folder":"/x","path":"/x","rows":[{"name":"a","file":true,"size":-1}]}}}`, `{"A":{"Page":{"folder":"/x"},"Why":"secret"}}`} {
		path := filepath.Join(t.TempDir(), "ops")
		check(t, os.WriteFile(path, []byte("#!/bin/sh\ncat >/dev/null &\nprintf '%s' '"+said+"'\n"), 0700))
		opsAre(t, path)
		if page, err := list(f.ids[0], dir); !errors.Is(err, ops.ErrAnswer) {
			t.Fatalf("%s: %+v, %v", said, page, err)
		}
	}
	// A box that stops while it lists is one that isn't open.
	begun := filepath.Join(t.TempDir(), "begun")
	path := filepath.Join(t.TempDir(), "ops")
	check(t, os.WriteFile(path, []byte("#!/bin/sh\n: >"+begun+"\nexec sleep 60\n"), 0700))
	opsAre(t, path)
	failed := make(chan error, 1)
	go func() {
		_, err := list(f.ids[0], dir)
		failed <- err
	}()
	until(t, "the listing to begin", func() bool { _, err := os.Stat(begun); return err == nil })
	check(t, f.m.SetRunning(t.Context(), f.ids[0], f.s, false))
	if err := <-failed; !errors.Is(err, ErrNotOpen) {
		t.Fatal(err)
	}
}
