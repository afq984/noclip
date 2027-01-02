package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"golang.org/x/sys/unix"
)

const rangeSession = "3d113af2-b9be-48b3-9f19-dd8c0c4c5a13"

func TestRangeAsked(t *testing.T) {
	home := t.TempDir()
	put(t, home+"/.claude/projects/-w/"+rangeSession+".jsonl", "data")
	if r, err := readRange(t, home, math.MaxInt64-1, 1); err != nil || r.Size != 4 || len(r.Data) != 0 {
		t.Errorf("the last offset: %+v %v", r, err)
	}
	if r, err := readRange(t, home, 0, 32<<20+1); err != nil || string(r.Data) != "data" {
		t.Errorf("the longest range: %+v %v", r, err)
	}
	for _, q := range []rangeOf{
		{"", 0, 1}, {"../" + rangeSession, 0, 1}, {rangeSession + "\n", 0, 1}, {"*", 0, 1}, {rangeSession + "/../" + rangeSession, 0, 1},
		{rangeSession, -1, 1}, {rangeSession, math.MinInt64, 1}, {rangeSession, 0, 0}, {rangeSession, 0, -1},
		{rangeSession, 0, 32<<20 + 2}, {rangeSession, 0, math.MaxInt64}, {rangeSession, math.MaxInt64, 1}, {rangeSession, math.MaxInt64 - 9, 10 + 1},
	} {
		// The hub doesn't ask that, and it isn't answered either.
		asked := ops.Box(home, func(context.Context, []byte, int32) ([]byte, error) {
			t.Errorf("%+v was asked", q)
			return nil, nil
		})
		if _, err := ReadRange(t.Context(), asked, q.Session, q.Off, q.N); !errors.Is(err, ErrStart) {
			t.Errorf("%+v: %v", q, err)
		}
		if _, err := ranges.At(t.Context(), served(home), q); !errors.Is(err, ErrStart) {
			t.Errorf("%+v, in the box: %v", q, err)
		}
	}
	for _, home := range []string{home[1:], home + "/../" + filepath.Base(home), home + "/", ""} {
		if _, err := ReadRange(t.Context(), served(home), rangeSession, 0, 1); !errors.Is(err, ErrStart) {
			t.Errorf("home %q: %v", home, err)
		}
	}
}

// served is a box whose noclip-ops runs here, on a home of this computer's.
func served(home string) ops.Place {
	return ops.Box(home, func(ctx context.Context, request []byte, most int32) ([]byte, error) {
		var out bytes.Buffer
		err := ops.Serve(ctx, bytes.NewReader(request), &out, Ops)
		if err == nil && out.Len() > int(most) {
			err = fmt.Errorf("%d bytes, more than %d", out.Len(), most)
		}
		return out.Bytes(), err
	})
}

func readRange(t *testing.T, home string, off, n int64) (Range, error) {
	t.Helper()
	return readRangeOf(t, home, rangeSession, off, n)
}

// readRangeOf reads as on Host and as in a box, which must be the same.
func readRangeOf(t *testing.T, home, session string, off, n int64) (Range, error) {
	t.Helper()
	host, failed := ReadRange(t.Context(), ops.Host(home), session, off, n)
	box, err := ReadRange(t.Context(), served(home), session, off, n)
	if (failed == nil) != (err == nil) || host.ID != box.ID || host.Size != box.Size || !bytes.Equal(host.Data, box.Data) {
		t.Errorf("host: %d bytes of %d in %q, %v; box: %d of %d in %q, %v", len(host.Data), host.Size, host.ID, failed, len(box.Data), box.Size, box.ID, err)
	}
	return box, err
}

func put(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func fileID(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}

// Every range of a file is its exact bytes, and stops only where the file
// ends.
func TestRangeBytes(t *testing.T) {
	home := t.TempDir()
	path := home + "/.claude/projects/-w/" + rangeSession + ".jsonl"
	check := func(data string, off, n int) {
		t.Helper()
		size := len(data)
		want := data[min(off, size):min(off+n, size)]
		r, err := readRange(t, home, int64(off), int64(n))
		if err != nil || string(r.Data) != want || r.Size != int64(size) || r.ID != fileID(t, path) {
			t.Fatalf("%d bytes at %d of %d: %d bytes of %d in %s, %v", n, off, size, len(r.Data), r.Size, r.ID, err)
		}
	}
	short := "字\x00\r\n\nend\n"
	put(t, path, short)
	for off := range len(short) + 2 {
		for n := 1; n <= len(short)+1; n++ {
			check(short, off, n)
		}
	}
	put(t, path, "")
	check("", 0, 5)
	var long strings.Builder
	for i := range 40000 {
		fmt.Fprintf(&long, "%d字", i)
	}
	put(t, path, long.String())
	for _, off := range []int{0, 1, 65535, 65536, 65537, 200001, long.Len() - 1, long.Len()} {
		for _, n := range []int{1, 65536, 65537, 131073, 1 << 20} {
			check(long.String(), off, n)
		}
	}
}

// Where the file can be, and what isn't one readable file: that's an
// error. Only listings that lack the file say that it's missing.
func TestRangeFile(t *testing.T) {
	const name = rangeSession + ".jsonl"
	type place struct{ home, projects string }
	missing := Range{}
	for what, c := range map[string]struct {
		make func(t *testing.T, p place)
		want string // the file's data; "missing", or "fails"
	}{
		"in a plain folder":  {func(t *testing.T, p place) { put(t, p.projects+"/-w/"+name, "data") }, "data"},
		"in odd folders":     {func(t *testing.T, p place) { put(t, p.projects+"/ a'b\"$(exit)\n*[x]/"+name, "data") }, "data"},
		"in a hidden folder": {func(t *testing.T, p place) { put(t, p.projects+"/.w/"+name, "data") }, "data"},
		"beside others": {func(t *testing.T, p place) {
			put(t, p.projects+"/-a/4"+name[1:], "other")
			put(t, p.projects+"/-b/x"+name, "other")
			put(t, p.projects+"/"+name, "not in a folder")
			put(t, p.projects+"/-w/"+name, "data")
		}, "data"},
		"a linked folder": {func(t *testing.T, p place) {
			put(t, p.home+"/elsewhere/"+name, "data")
			must0(t, os.MkdirAll(p.projects, 0700), os.Symlink("../../elsewhere", p.projects+"/-w"))
		}, "data"},
		"a folder and a link to it": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/"+name, "data")
			must0(t, os.Symlink("-w", p.projects+"/-link"))
		}, "data"},
		"a linked file": {func(t *testing.T, p place) {
			put(t, p.home+"/file", "data")
			must0(t, os.MkdirAll(p.projects+"/-w", 0700), os.Symlink("../../../file", p.projects+"/-w/"+name))
		}, "data"},
		"linked parents": {func(t *testing.T, p place) {
			put(t, p.home+"/real/-w/"+name, "data")
			must0(t, os.MkdirAll(p.home+"/dot", 0700), os.Symlink("dot", p.home+"/.claude"), os.Symlink("../real", p.home+"/dot/projects"))
		}, "data"},
		"a closed folder beside it": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/"+name, "data")
			must0(t, os.Mkdir(p.projects+"/-closed", 0))
		}, "data"},

		"an empty home":   {func(t *testing.T, p place) {}, "missing"},
		"no projects":     {func(t *testing.T, p place) { must0(t, os.Mkdir(p.home+"/.claude", 0700)) }, "missing"},
		"no folders":      {func(t *testing.T, p place) { must0(t, os.MkdirAll(p.projects, 0700)) }, "missing"},
		"another session": {func(t *testing.T, p place) { put(t, p.projects+"/-w/4"+name[1:], "other") }, "missing"},

		"two files": {func(t *testing.T, p place) {
			put(t, p.projects+"/-a/"+name, "data")
			put(t, p.projects+"/-b/"+name, "data")
		}, "fails"},
		"a closed folder": {func(t *testing.T, p place) {
			must0(t, os.MkdirAll(p.projects, 0700), os.Mkdir(p.projects+"/-closed", 0))
		}, "fails"},
		"closed projects": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/"+name, "data")
			must0(t, os.Chmod(p.projects, 0))
		}, "fails"},
		"unlisted projects": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/"+name, "data")
			must0(t, os.Chmod(p.projects, 0100))
		}, "fails"},
		"listed but closed projects": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/"+name, "data")
			must0(t, os.Chmod(p.projects, 0400))
		}, "fails"},
		"a listed but closed folder": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/"+name, "data")
			must0(t, os.Chmod(p.projects+"/-w", 0400))
		}, "fails"},
		"a link through a closed folder": {func(t *testing.T, p place) {
			put(t, p.home+"/closed/-w/"+name, "data")
			must0(t, os.MkdirAll(p.projects, 0700), os.Symlink("../../closed/-w", p.projects+"/-w"), os.Chmod(p.home+"/closed", 0600))
		}, "fails"},
		"a folder link to nowhere": {func(t *testing.T, p place) {
			must0(t, os.MkdirAll(p.projects, 0700), os.Symlink("nowhere", p.projects+"/-w"))
		}, "fails"},
		"a folder link to nowhere beside it": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/"+name, "data")
			must0(t, os.Symlink("nowhere", p.projects+"/-a"))
		}, "data"},
		"a file for a folder": {func(t *testing.T, p place) { put(t, p.projects+"/-w", "data") }, "missing"},
		"an unlisted folder with the file": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/"+name, "data")
			must0(t, os.Chmod(p.projects+"/-w", 0100))
		}, "data"},
		"an unlisted folder without it": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/4"+name[1:], "other")
			must0(t, os.Chmod(p.projects+"/-w", 0100))
		}, "fails"},
		"an unlisted folder beside it": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/"+name, "data")
			must0(t, os.Mkdir(p.projects+"/-a", 0100), os.Mkdir(p.projects+"/-z", 0100))
		}, "data"},
		"an unlisted home": {func(t *testing.T, p place) { must0(t, os.Chmod(p.home, 0100)) }, "fails"},
		"an unlisted home with the file": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/"+name, "data")
			must0(t, os.Chmod(p.home, 0100))
		}, "data"},
		"an unlisted .claude": {func(t *testing.T, p place) { must0(t, os.Mkdir(p.home+"/.claude", 0100)) }, "fails"},
		"an unlisted .claude with the file": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/"+name, "data")
			must0(t, os.Chmod(p.home+"/.claude", 0100))
		}, "data"},
		"a closed .claude": {func(t *testing.T, p place) { must0(t, os.Mkdir(p.home+"/.claude", 0)) }, "fails"},
		"a closed file": {func(t *testing.T, p place) {
			put(t, p.projects+"/-w/"+name, "data")
			must0(t, os.Chmod(p.projects+"/-w/"+name, 0))
		}, "fails"},
		"a dangling link": {func(t *testing.T, p place) {
			must0(t, os.MkdirAll(p.projects+"/-w", 0700), os.Symlink("nowhere", p.projects+"/-w/"+name))
		}, "fails"},
		"a dangling .claude": {func(t *testing.T, p place) { must0(t, os.Symlink("nowhere", p.home+"/.claude")) }, "fails"},
		"projects is a file": {func(t *testing.T, p place) { put(t, p.projects, "data") }, "fails"},
		"a folder":           {func(t *testing.T, p place) { must0(t, os.MkdirAll(p.projects+"/-w/"+name, 0700)) }, "fails"},
		"a pipe": {func(t *testing.T, p place) {
			must0(t, os.MkdirAll(p.projects+"/-w", 0700), syscall.Mkfifo(p.projects+"/-w/"+name, 0600))
		}, "fails"},
		"a device": {func(t *testing.T, p place) {
			must0(t, os.MkdirAll(p.projects+"/-w", 0700), os.Symlink("/dev/zero", p.projects+"/-w/"+name))
		}, "fails"},
	} {
		for _, home := range []string{"home", " -h '\"$(exit 3)\n*"} {
			t.Run(what, func(t *testing.T) {
				p := place{home: t.TempDir() + "/" + home}
				p.projects = p.home + "/.claude/projects"
				must0(t, os.Mkdir(p.home, 0700))
				t.Cleanup(func() { exec.Command("chmod", "-R", "u+rwX", p.home).Run() })
				c.make(t, p)
				r, err := readRange(t, p.home, 0, 100)
				switch {
				case c.want == "fails" && (err == nil || errors.Is(err, os.ErrNotExist)):
					t.Errorf("%+v %v, want a failure", r, err)
				case c.want == "missing" && (err != nil || r.ID != missing.ID || r.Data != nil):
					t.Errorf("%+v %v, want no file", r, err)
				case c.want == "data" && (err != nil || string(r.Data) != "data" || r.ID == ""):
					t.Errorf("%q in %q, %v", r.Data, r.ID, err)
				}
			})
		}
	}
}

// A failure to look is an error each time, and the next read after it's
// repaired gets the exact bytes.
func TestRangeRetry(t *testing.T) {
	for name, closed := range map[string]string{"projects": ".claude/projects", "a folder": ".claude/projects/-w", "a link's parent": "real"} {
		home := t.TempDir()
		put(t, home+"/real/-w/"+rangeSession+".jsonl", "the exact bytes")
		must0(t, os.MkdirAll(home+"/.claude/projects", 0700))
		if closed == "real" {
			must0(t, os.Symlink("../../real/-w", home+"/.claude/projects/-w"))
		} else {
			must0(t, os.Rename(home+"/real/-w", home+"/.claude/projects/-w"))
		}
		for _, mode := range []os.FileMode{0400, 0, 0400} {
			must0(t, os.Chmod(home+"/"+closed, mode))
			r, err := readRange(t, home, 4, 100)
			must0(t, os.Chmod(home+"/"+closed, 0700))
			if err == nil {
				t.Errorf("%s at mode %o: %+v, want an error", name, mode, r)
			}
			if r, err := readRange(t, home, 4, 100); err != nil || string(r.Data) != "exact bytes" {
				t.Errorf("%s reopened: %q %v", name, r.Data, err)
			}
		}
	}
}

// A folder that can be searched but not listed is an error on a miss, and
// no obstacle to the file itself.
func TestRangeUnlisted(t *testing.T) {
	home := t.TempDir()
	folder := home + "/.claude/projects/-w"
	put(t, folder+"/other.jsonl", "other")
	t.Cleanup(func() { os.Chmod(folder, 0700) }) // so that it can be removed
	must0(t, os.Chmod(folder, 0100))
	if r, err := readRange(t, home, 0, 100); err == nil {
		t.Errorf("unlisted, without the file: %+v", r)
	}
	must0(t, os.Chmod(folder, 0700))
	if r, err := readRange(t, home, 0, 100); err != nil || r.ID != "" {
		t.Errorf("listed, without the file: %+v %v", r, err)
	}
	put(t, folder+"/"+rangeSession+".jsonl", "the exact bytes")
	must0(t, os.Chmod(folder, 0100))
	if r, err := readRange(t, home, 4, 100); err != nil || string(r.Data) != "exact bytes" {
		t.Errorf("unlisted, with the file: %q %v", r.Data, err)
	}
}

func must0(t *testing.T, errs ...error) {
	t.Helper()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
}

// The file that was found is the one that's read, whatever has its name by then.
func TestRangePinned(t *testing.T) {
	for name, replace := range map[string]func(path string) error{
		"a file":  func(path string) error { return os.WriteFile(path, []byte("other"), 0600) },
		"a pipe":  func(path string) error { return syscall.Mkfifo(path, 0600) },
		"a link":  func(path string) error { return os.Symlink("/dev/zero", path) },
		"nothing": func(string) error { return nil },
	} {
		home := t.TempDir()
		path := home + "/.claude/projects/-w/" + rangeSession + ".jsonl"
		put(t, path, "data")
		pin, err := find(home, rangeSession)
		must0(t, err, os.Rename(path, path+".old"), replace(path))
		f, err := openPinned(pin)
		must0(t, err)
		if data, err := io.ReadAll(f); err != nil || string(data) != "data" {
			t.Errorf("%s: %q, %v", name, data, err)
		}
		must0(t, f.Close(), pin.Close())
	}
}

// What isn't a regular file is never opened, which could do something.
func TestRangeSpecial(t *testing.T) {
	home := t.TempDir()
	path := home + "/.claude/projects/-w/" + rangeSession + ".jsonl"
	must0(t, os.MkdirAll(filepath.Dir(path), 0700), syscall.Mkfifo(path, 0600))
	watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	must0(t, err)
	defer unix.Close(watch)
	_, err = unix.InotifyAddWatch(watch, path, unix.IN_OPEN)
	must0(t, err)
	opened := func() bool {
		n, _ := unix.Read(watch, make([]byte, 4096))
		return n > 0
	}
	if r, err := readRange(t, home, 0, 10); err == nil || opened() {
		t.Errorf("%+v, %v, or it was opened", r, err)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
	must0(t, err, f.Close())
	if !opened() {
		t.Error("an opening isn't seen")
	}
}

// during changes the file halfway through the first read.
type during struct {
	*os.File
	change func()
}

func (d *during) ReadAt(b []byte, off int64) (int, error) {
	if d.change == nil {
		return d.File.ReadAt(b, off)
	}
	half := len(b) / 2
	n, err := d.File.ReadAt(b[:half], off)
	if err != nil {
		return n, err
	}
	d.change()
	d.change = nil
	more, err := d.File.ReadAt(b[half:], off+int64(half))
	return n + more, err
}

func TestRangeDuring(t *testing.T) {
	old := strings.Repeat("old row\n", 30000) // several blocks of the second read
	other := strings.ReplaceAll(old, "o", "n")
	for name, c := range map[string]struct {
		change func(path string) error
		same   bool
	}{
		"appended to": {func(path string) error { return os.WriteFile(path, []byte(old+"more"), 0600) }, true},
		"replaced by rename": {func(path string) error {
			return errors.Join(os.WriteFile(path+".new", []byte(other), 0600), os.Rename(path+".new", path))
		}, true},
		"removed":            {os.Remove, true},
		"rewritten in place": {func(path string) error { return os.WriteFile(path, []byte(other), 0600) }, false},
		"its last byte":      {func(path string) error { return os.WriteFile(path, []byte(old[:len(old)-1]+"x"), 0600) }, true},
		"its first byte":     {func(path string) error { return os.WriteFile(path, []byte("x"+old[1:]), 0600) }, false},
		"cut short":          {func(path string) error { return os.Truncate(path, 100) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			path := t.TempDir() + "/file"
			put(t, path, old)
			f, err := os.Open(path)
			must0(t, err)
			defer f.Close()
			data, err := readTwice(t.Context(), &during{f, func() { must0(t, c.change(path)) }}, 0, int64(len(old)))
			want := old
			if name == "its last byte" { // both reads have the new one
				want = old[:len(old)-1] + "x"
			}
			if c.same && (err != nil || string(data) != want) || !c.same && (!errors.Is(err, ErrRange) || data != nil) {
				t.Fatalf("%d bytes, %v", len(data), err)
			}
		})
	}
}

// What a box says is a range of what was asked for, or an error.
func TestRangeSaid(t *testing.T) {
	const body = "0123456789"
	say := func(said string, off, n int64) (Range, error) {
		return ReadRange(t.Context(), ops.Box("/home/u", func(_ context.Context, _ []byte, most int32) ([]byte, error) {
			if want := (n+2)/3*4 + 4<<10; int64(most) != want {
				t.Errorf("%d bytes for a range of %d, want %d", most, n, want)
			}
			return []byte(said), nil
		}), rangeSession, off, n)
	}
	report := func(id string, size int64, body string) string {
		out, err := json.Marshal(map[string]rangeIs{"A": {ID: id, Size: &size, Data: []byte(body)}})
		must0(t, err)
		return string(out)
	}
	if r, err := say(report("59:7", 30, body), 20, 100); err != nil || r.ID != "59:7" || r.Size != 30 || string(r.Data) != body {
		t.Errorf("to the end: %+v %v", r, err)
	}
	if r, err := say(report("59:7", 30, body), 5, 10); err != nil || string(r.Data) != body {
		t.Errorf("inside: %+v %v", r, err)
	}
	if r, err := say(report("59:7", 30, ""), 31, 10); err != nil || r.Size != 30 || len(r.Data) != 0 {
		t.Errorf("past the end: %+v %v", r, err)
	}
	if r, err := say(`{"A":{"Missing":true,"Data":null}}`, 0, 10); err != nil || r.ID != "" {
		t.Errorf("missing: %+v %v", r, err)
	}
	if r, err := say(report("59:7", 0, ""), 0, 10); err != nil || r.ID != "59:7" {
		t.Errorf("empty: %+v %v", r, err)
	}
	// None of these says that there's no file, or an empty one.
	for _, said := range []string{`{"A":null}`, `{"A":{}}`, `{}`, `{"A":{"Missing":false}}`, `{"A":{"ID":"","Size":0,"Data":""}}`,
		`{"A":{"Size":0,"Data":""}}`, `{"A":{"ID":"59:7","Data":""}}`, `{"A":{"ID":"59:7","Size":0}}`, `{"A":{"ID":"59:7","Size":0,"Data":null}}`,
		`{"A":{"Missing":true,"ID":"59:7","Size":0,"Data":""}}`, `{"A":{"Missing":true,"Size":0}}`, `{"A":{"Missing":true,"Data":""}}`} {
		if r, err := say(said, 0, 10); !errors.Is(err, ErrRange) && !errors.Is(err, ops.ErrAnswer) || r.ID != "" || r.Data != nil {
			t.Errorf("%s: %+v %v", said, r, err)
		}
	}
	for _, said := range []string{`{"Failed":"private-sentinel"}`, `{"Failed":"private-sentinel","Is":9}`, `{"Failed":"private-sentinel","Is":2}`} {
		if _, err := say(said, 0, 10); !errors.Is(err, ErrRange) || strings.Contains(err.Error(), "sentinel") {
			t.Errorf("%s: %v", said, err)
		}
	}
	for name, c := range map[string]struct {
		said string
		want error
	}{
		"a short body":       {report("59:7", 30, body[:9]), ErrRange},
		"a long body":        {report("59:7", 30, body+"x"), ErrRange},
		"a longer file":      {report("59:7", 31, body), ErrRange},
		"a shorter file":     {report("59:7", 29, body), ErrRange},
		"a negative size":    {report("59:7", -1, ""), ErrRange},
		"no ID":              {report("", 30, body), ErrRange},
		"no ID, and a size":  {report("", 30, ""), ErrRange},
		"an odd ID":          {report("59:x", 30, body), ErrRange},
		"an ID with more":    {report("59:7\n", 30, body), ErrRange},
		"a long ID":          {report("59:"+strings.Repeat("7", 21), 30, body), ErrRange},
		"a change meanwhile": {`{"Failed":"x","Is":2}`, ErrRange},
		"nothing":            {"", ops.ErrAnswer},
		"cut":                {report("59:7", 30, body)[:20], ops.ErrAnswer},
		"data after it":      {report("59:7", 30, body) + "x", ops.ErrAnswer},
		"a size too big":     {`{"A":{"ID":"59:7","Size":99999999999999999999,"Data":""}}`, ops.ErrAnswer},
	} {
		if r, err := say(c.said, 20, 100); !errors.Is(err, c.want) || r.ID != "" || r.Data != nil {
			t.Errorf("%s: %+v %v, want %v", name, r, err, c.want)
		}
	}
}
