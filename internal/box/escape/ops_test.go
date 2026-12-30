package escape

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"golang.org/x/sys/unix"
)

// The box's home has the same path as the host's, and both have files of the same names. What the
// hub asks of a box is read there, and the host's files stay unread.
func TestOpsInBox(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	program, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("NOCLIP_OPS_BIN")))
	if err != nil {
		t.Fatal(err)
	}
	inside, work := h.data+"/boxes/"+boxID+"/home", h.home+"/work/src"
	b := h.startReal(t, boxID, nil).client(t, "")
	write(t, h.programs+"/noclip-ops", string(program), 0700) // while the box runs, as a new hub does
	box := ops.Box(h.home, func(ctx context.Context, request []byte) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return b.Attach(ctx, client.Command{Args: []string{launch.ProgramsDir + "/noclip-ops"}, Dir: "/", Env: []string{}}, request, 1<<20)
	})
	// Each place has its own answer to everything that is asked.
	write(t, h.home+"/.codex/config.toml", "", 0600)
	write(t, h.home+"/work/src/.git/HEAD", "", 0600)
	write(t, inside+"/.codex/config.toml", "", 0600)
	write(t, inside+"/work/.git/HEAD", "", 0600)
	if err := os.MkdirAll(inside+"/work/src", 0700); err != nil {
		t.Fatal(err)
	}
	read := watchReads(t, h.home, h.data)
	reads := map[string]func(ops.Place) (string, error){
		"the project to trust": func(p ops.Place) (string, error) { return codex.Project.At(t.Context(), p, work) },
	}
	want := map[string][2]string{ // in the box, on the host
		"the project to trust": {h.home + "/work", h.home + "/work/src"},
	}
	for name, ask := range reads {
		if got, err := ask(box); err != nil || got != want[name][0] {
			t.Errorf("%s, in the box: %q, %v", name, got, err)
		}
		if got := read(); len(got) != 0 {
			t.Errorf("%s, of the box: the host's %q were read", name, got)
		}
		if got, err := ask(ops.Host(h.home)); err != nil || got != want[name][1] {
			t.Errorf("%s, on the host: %q, %v", name, got, err)
		}
		if got := read(); len(got) == 0 { // so that a read would have been seen
			t.Errorf("%s, of the host: no file was read", name)
		}
	}
}

// watchReads returns a function that says what was opened since the last time, of all in dir now
// that isn't in but.
func watchReads(t *testing.T, dir, but string) func() []string {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	watched := map[int32]string{}
	if err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		if p == but {
			return filepath.SkipDir
		}
		w, err := unix.InotifyAddWatch(fd, p, unix.IN_OPEN|unix.IN_ACCESS)
		watched[int32(w)] = strings.TrimPrefix(p, dir)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read := func() (names []string) {
		buf := make([]byte, 64<<10)
		for {
			n, err := unix.Read(fd, buf)
			if err != nil || n <= 0 {
				return slices.Compact(names)
			}
			for at := 0; at < n; {
				w := int32(uint32(buf[at]) | uint32(buf[at+1])<<8 | uint32(buf[at+2])<<16 | uint32(buf[at+3])<<24)
				size := int(buf[at+12]) | int(buf[at+13])<<8
				names = append(names, watched[w]+"/"+strings.TrimRight(string(buf[at+16:at+16+size]), "\x00"))
				at += 16 + size
			}
		}
	}
	read() // the walk itself
	return read
}
