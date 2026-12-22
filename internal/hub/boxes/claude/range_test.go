package claude

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

const rangeSession = "3d113af2-b9be-48b3-9f19-dd8c0c4c5a13"

func TestRangeCommand(t *testing.T) {
	cmd, err := RangeCommand("/home/u", rangeSession, 5, 32<<20+1)
	if err != nil || !slices.Equal(cmd.Args, []string{"/bin/bash", "-c", rangeScript, "noclip-range", "/home/u", rangeSession, "5", "33554433"}) ||
		!slices.Equal(cmd.Env, []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LC_ALL=C"}) || cmd.Dir != "/" {
		t.Errorf("%+v %v", cmd, err)
	}
	if _, err := RangeCommand("/home/u", rangeSession, math.MaxInt64-1, 1); err != nil {
		t.Errorf("the last offset: %v", err)
	}
	for _, c := range []struct {
		home, session string
		off, n        int64
	}{
		{"home/u", rangeSession, 0, 1}, {"/home/../u", rangeSession, 0, 1}, {"", rangeSession, 0, 1},
		{"/home/u", "", 0, 1}, {"/home/u", "../" + rangeSession, 0, 1}, {"/home/u", rangeSession + "\n", 0, 1}, {"/home/u", "*", 0, 1},
		{"/home/u", rangeSession, -1, 1}, {"/home/u", rangeSession, math.MinInt64, 1}, {"/home/u", rangeSession, 0, 0}, {"/home/u", rangeSession, 0, -1},
		{"/home/u", rangeSession, 0, 32<<20 + 2}, {"/home/u", rangeSession, math.MaxInt64, 1}, {"/home/u", rangeSession, math.MaxInt64 - 9, 10 + 1},
	} {
		if _, err := RangeCommand(c.home, c.session, c.off, c.n); !errors.Is(err, ErrStart) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// readRange runs the real helper script on this computer. Its standard error
// must be empty.
func readRange(t *testing.T, home string, off, n int64, env ...string) (Range, error) {
	t.Helper()
	return readRangeOf(t, home, rangeSession, off, n, env...)
}

func readRangeOf(t *testing.T, home, session string, off, n int64, env ...string) (Range, error) {
	t.Helper()
	cmd, err := RangeCommand("/home/u", session, off, n)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Args[4] = home
	run := exec.Command(cmd.Args[0], cmd.Args[1:]...)
	var stderr bytes.Buffer
	run.Env, run.Dir, run.Stderr = append(cmd.Env, env...), cmd.Dir, &stderr
	out, err := run.Output()
	if stderr.Len() > 0 {
		t.Errorf("the helper wrote to its standard error: %q", stderr.Bytes())
	}
	if err != nil {
		return Range{}, err
	}
	if extra := len(out) - int(n); extra > RangeFrame {
		t.Errorf("%d bytes around the range", extra)
	}
	return ParseRange(out, off, n)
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

// Where the file can be, and what isn't one readable file: that fails the
// helper. Only listings that lack the file say that it's missing.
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
				switch exit, failed := errors.AsType[*exec.ExitError](err); {
				case c.want == "fails" && (!failed || exit.ExitCode() != 1):
					t.Errorf("%+v %v, want status 1", r, err)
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
			if exit, failed := errors.AsType[*exec.ExitError](err); !failed || exit.ExitCode() != 1 {
				t.Errorf("%s at mode %o: %+v %v, want status 1", name, mode, r, err)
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

// What happens to the file while the helper reads it, played by a dd that
// changes it halfway through the first read, and each tool failing.
func TestRangeDuring(t *testing.T) {
	old := strings.Repeat("old row\n", 30000) // several of dd's blocks
	half := len(old) / 2
	const path = `"$HOME_/.claude/projects/-w/` + rangeSession + `.jsonl"`
	dd := func(change string) string {
		return `#!/bin/bash
real() { /usr/bin/dd "$@"; }
if [ -e "$HOME_/once" ]; then real "$@"; exit; fi
: > "$HOME_/once"
real "$@" | head -c ` + fmt.Sprint(half) + "\n" + change + `
real "$@" | tail -c +` + fmt.Sprint(half+1)
	}
	for name, c := range map[string]struct {
		tool, script string
		want         string // the data, "unusable" or "fails"
	}{
		"appended to":        {"dd", dd("echo more >> " + path), old},
		"replaced by rename": {"dd", dd(`tr o n < ` + path + ` > "$HOME_/new"; mv "$HOME_/new" ` + path), old},
		"removed":            {"dd", dd("rm " + path), old},
		"rewritten in place": {"dd", dd(`tr o n < ` + path + ` > "$HOME_/new"; cat "$HOME_/new" > ` + path), "unusable"},
		"cut short":          {"dd", dd("truncate -s 100 " + path), "unusable"},
		"dd fails":           {"dd", "#!/bin/bash\nexit 1", "fails"},
		"dd fails at the end of its first read": {"dd", `#!/bin/bash
/usr/bin/dd "$@"
if ! [ -e "$HOME_/once" ]; then : > "$HOME_/once"; exit 1; fi`, "fails"},
		"dd fails at the end of its second read": {"dd", `#!/bin/bash
/usr/bin/dd "$@"
if [ -e "$HOME_/once" ]; then exit 1; fi
: > "$HOME_/once"`, "fails"},
		"sha256sum fails":              {"sha256sum", "#!/bin/bash\ncat >/dev/null; exit 1", "fails"},
		"stat fails":                   {"stat", "#!/bin/bash\necho 1:2 5; exit 1", "fails"},
		"ls fails":                     {"ls", "#!/bin/bash\necho .claude; echo projects; exit 1", "fails"},
		"entries listed but not found": {"ls", "#!/bin/bash\nif [ -e \"$3/-w\" ]; then rm -r \"$3/-w\"; fi; echo .claude; echo projects", "fails"},
		"a wrong sum":                  {"sha256sum", "#!/bin/bash\ncat >/dev/null; printf '%064d  -\\n' 0", "unusable"},
	} {
		t.Run(name, func(t *testing.T) {
			home, bin := t.TempDir(), t.TempDir()
			file := home + "/.claude/projects/-w/" + rangeSession + ".jsonl"
			put(t, file, old)
			must0(t, os.WriteFile(bin+"/"+c.tool, []byte(c.script), 0700))
			r, err := readRange(t, home, 0, 1<<20, "PATH="+bin+":/usr/bin:/bin", "HOME_="+home)
			_, failed := errors.AsType[*exec.ExitError](err)
			switch {
			case c.want == "unusable" && !errors.Is(err, ErrRange), c.want == "fails" && !failed, len(c.want) > 10 && (err != nil || string(r.Data) != c.want):
				t.Fatalf("%d bytes, %v; want %.10s", len(r.Data), err, c.want)
			}
		})
	}
}

func TestParseRange(t *testing.T) {
	report := func(head, body, sum string) string {
		if sum == "" {
			sum = fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
		}
		return head + "\n" + body + "\nend " + sum + "\n"
	}
	const body = "0123456789"
	good := report("noclip-range 1 59:7 30", body, "")
	if r, err := ParseRange([]byte(good), 20, 100); err != nil || r.ID != "59:7" || r.Size != 30 || string(r.Data) != body {
		t.Errorf("to the end: %+v %v", r, err)
	}
	if r, err := ParseRange([]byte(good), 5, 10); err != nil || string(r.Data) != body {
		t.Errorf("inside: %+v %v", r, err)
	}
	tricky := "\nend " + strings.Repeat("0", 64) + "\n"
	if r, err := ParseRange([]byte(report("noclip-range 1 59:7 1000", tricky, "")), 0, int64(len(tricky))); err != nil || string(r.Data) != tricky {
		t.Errorf("bytes like an ending: %+v %v", r, err)
	}
	if r, err := ParseRange([]byte(report("noclip-range 1 59:7 30", "", "")), 31, 10); err != nil || r.Size != 30 || len(r.Data) != 0 {
		t.Errorf("past the end: %+v %v", r, err)
	}
	if r, err := ParseRange([]byte("noclip-range 1 missing\n"), 0, 10); err != nil || r.ID != "" {
		t.Errorf("missing: %+v %v", r, err)
	}
	for _, c := range [][2]int64{{20, -1}, {20, 0}, {-1, 100}, {20, 32<<20 + 2}, {math.MaxInt64, 100}} {
		for _, out := range []string{good, "noclip-range 1 missing\n"} {
			if r, err := ParseRange([]byte(out), c[0], c[1]); !errors.Is(err, ErrRange) || r.Data != nil {
				t.Errorf("%.22q for a range no command reads, %v: %+v %v", out, c, r, err)
			}
		}
	}
	for name, out := range map[string]string{
		"nothing":           "",
		"a short body":      report("noclip-range 1 59:7 30", body[:9], ""),
		"a long body":       report("noclip-range 1 59:7 30", body+"x", ""),
		"a longer file":     report("noclip-range 1 59:7 31", body, ""),
		"a shorter file":    report("noclip-range 1 59:7 29", body, ""),
		"other bytes":       report("noclip-range 1 59:7 30", "012345678x", fmt.Sprintf("%x", sha256.Sum256([]byte(body)))),
		"no ending":         good[:len(good)-1],
		"cut in its head":   good[:12],
		"data after it":     good + "x",
		"data before it":    "x" + good,
		"another version":   strings.Replace(good, "range 1", "range 2", 1),
		"no size":           report("noclip-range 1 59:7", body, ""),
		"a signed size":     report("noclip-range 1 59:7 +30", body, ""),
		"a padded size":     report("noclip-range 1 59:7 030", body, ""),
		"a size too big":    report("noclip-range 1 59:7 99999999999999999999", strings.Repeat("0", 100), ""),
		"no ID":             report("noclip-range 1  30", body, ""),
		"an odd ID":         report("noclip-range 1 59:x 30", body, ""),
		"missing, and more": "noclip-range 1 missing\n\n",
		"missing, cut":      "noclip-range 1 missing",
	} {
		if r, err := ParseRange([]byte(out), 20, 100); !errors.Is(err, ErrRange) || !strings.HasPrefix(err.Error(), "claude: unusable") || r.ID != "" || r.Data != nil {
			t.Errorf("%s: %+v %v", name, r, err)
		}
	}
}
