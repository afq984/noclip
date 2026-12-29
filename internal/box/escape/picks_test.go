package escape

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"golang.org/x/sys/unix"
)

// pickScript runs as the box process: it looks, waits for the host to change
// the folder, and looks again. It holds the box's listener until it ends.
const pickScript = `#!/usr/bin/bash
cd "$HOME"
d=/host$1
other=/host$2
look() {
	for f in inplace replaced deleted added-asked "$@" sub/in; do
		printf '%s=%s\n' "$f" "$(cat "$d/$f" 2>&1 | tr '\n' ' ')"
	done
	printf 'ls=%s\n' "$(ls "$d" | tr '\n' ' ')"
	printf 'probe=%s\n' "$(/run/noclip/bin/noclip-box-test box-probe "$d" >/dev/null 2>&1 && echo refused || echo REACHED)"
	printf 'write=%s\n' "$( (echo x >"$d/inplace") 2>&1 | grep -o 'Read-only file system')"
	printf 'create=%s\n' "$( (echo x >"$d/created") 2>&1 | grep -o 'Read-only file system')"
	printf 'move=%s\n' "$(mv /host/tmp /host/moved 2>&1 | grep -o 'Read-only file system')"
	printf 'link-out=%s\n' "$(cat "$d/out" >/dev/null 2>&1 && echo READ || echo nothing)"
	printf 'self-fds=%s\n' "$(for n in /proc/$$/fd/*; do readlink "$n"; done | grep -c -e picked -e /more/ -e probe -e empty)"
	printf 'other-fds=%s\n' "$(for n in /proc/[0-9]*/fd/*; do readlink "$n"; done 2>/dev/null | grep -c -e picked -e /more/ -e box-folders)"
	printf 'gnupg=%s\n' "$(ls "$other" 2>&1 | tr '\n' ' ')"
	printf 'env=%s\n' "$(tr '\0' '\n' </proc/$$/environ | cut -d= -f1 | sort | tr '\n' ' ')"
}
look >first.new 2>&1; mv first.new first
until [ -e go ]; do sleep 0.05; done
look added-unasked >second.new 2>&1; mv second.new second
sleep 3600
`

// hungCheck is the launcher's look at a folder, which for a folder named
// hung never answers, as one on a filesystem that doesn't.
func hungCheck() error {
	b, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	if bytes.Contains(b, []byte(`/hung"`)) {
		time.Sleep(time.Hour)
	}
	return launch.Check(bytes.NewReader(b), os.Stdout)
}

func await(t *testing.T, path string, log func() string) map[string]string {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		t.Logf("%s:\n%s", filepath.Base(path), b)
		got := map[string]string{}
		for _, line := range strings.Split(string(b), "\n") {
			k, v, _ := strings.Cut(line, "=")
			got[k] = strings.TrimSpace(v)
		}
		return got
	}
	t.Fatalf("the box never wrote %s\n%s", path, log())
	return nil
}

func pickReport(t *testing.T, h *host) map[string]launch.Folder {
	t.Helper()
	b, err := os.ReadFile(launch.ReportPath(h.run, boxID))
	if err != nil {
		t.Fatal(err)
	}
	var r launch.Report
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	got := map[string]launch.Folder{}
	for _, f := range r.Folders {
		got[f.Path] = f
	}
	return got
}

// A box reads a picked folder and can do nothing else with it: no write, no
// socket or FIFO of the host's, no descriptor of the folder itself.
func TestPickedFolder(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	picked, gnupg := h.root+"/picked", h.root+"/gnupg"
	for name, content := range map[string]string{"inplace": "one", "replaced": "one", "deleted": "one", "sub/in": "one"} {
		write(t, picked+"/"+name, content, 0600)
	}
	if err := os.Symlink(h.state+"/secrets.json", picked+"/out"); err != nil {
		t.Fatal(err)
	}
	// The host listens on a socket and reads a FIFO in the folder.
	listen(t, picked+"/s")
	if err := unix.Mkfifo(picked+"/p", 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := os.OpenFile(picked+"/p", os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := launch.Probe(picked); err == nil {
		t.Fatal("the probe passes on the host, where both are reached")
	}
	// A folder no other mount may hold, with an agent's socket.
	listen(t, gnupg+"/S.gpg-agent")

	h.config.Program, h.config.Args = "picks.sh", []string{picked, gnupg}
	write(t, h.programs+"/picks.sh", pickScript, 0700)
	h.config.Protected = append(h.config.Protected, gnupg)
	h.config.PickExempt = []string{h.home + "/.config/herdr", gnupg}
	h.config.Picks = []string{picked, gnupg}
	// Enough folders that their descriptors pass 9.
	for i := range 12 {
		p := fmt.Sprintf("%s/more/%d", h.root, i)
		write(t, p+"/f", "", 0600)
		h.config.Picks = append(h.config.Picks, p)
	}
	bx := startBox(t, h.config, nil)
	out := h.data + "/boxes/" + boxID + "/home/"
	first := await(t, out+"first", bx.log)

	for p, f := range pickReport(t, h) {
		if !f.Given {
			t.Fatalf("%s was left out: %+v\n%s", p, f, bx.log())
		}
	}
	for k, want := range map[string]string{"inplace": "one", "replaced": "one", "deleted": "one", "sub/in": "one",
		"probe": "refused", "write": "Read-only file system", "create": "Read-only file system", "move": "Read-only file system",
		"link-out": "nothing", "self-fds": "0", "other-fds": "0", "gnupg": "S.gpg-agent", "env": "HOME PATH PWD"} {
		if first[k] != want {
			t.Errorf("%s = %q, want %q", k, first[k], want)
		}
	}

	// The host edits the folder while the box runs, and nothing refreshes it.
	if err := os.WriteFile(picked+"/inplace", []byte("two, longer"), 0600); err != nil {
		t.Fatal(err)
	}
	write(t, picked+"/new", "two", 0600)
	if err := os.Rename(picked+"/new", picked+"/replaced"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(picked + "/deleted"); err != nil {
		t.Fatal(err)
	}
	write(t, picked+"/added-asked", "two", 0600)
	write(t, picked+"/added-unasked", "two", 0600)
	write(t, out+"go", "", 0600)
	second := await(t, out+"second", bx.log)
	// What the box sees is recorded, not promised; the refusals are.
	for _, k := range []string{"probe", "write", "create", "link-out", "self-fds", "other-fds"} {
		if second[k] != first[k] {
			t.Errorf("after the host's edits, %s = %q, want %q", k, second[k], first[k])
		}
	}
	bx.process.Kill()
	<-bx.exited
}

// A folder a box may not have, or can't be given, is left out; the box starts
// with the rest.
func TestPickedFolderLeftOut(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	good := h.root + "/good"
	write(t, good+"/inplace", "one", 0600)
	write(t, h.root+"/file", "", 0600)
	if err := os.Symlink(good, h.root+"/link"); err != nil {
		t.Fatal(err)
	}
	// Somebody on the host gave another box's file a second name.
	if err := os.MkdirAll(h.root+"/linked", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(h.data+"/boxes/other/home/notes.txt", h.root+"/linked/notes"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		good:                      "",
		h.root + "/missing":       launch.FolderMissing,
		h.root + "/file":          launch.FolderNotFolder,
		h.root + "/link":          launch.FolderLink,
		h.root + "/linked":        launch.FolderBoxFile,
		h.home:                    launch.FolderProtected,
		h.state:                   launch.FolderProtected,
		h.run:                     launch.FolderProtected,
		h.data + "/boxes/other":   launch.FolderProtected,
		h.home + "/.config/herdr": "",
		"/proc":                   launch.FolderProtected,
	}
	h.config.PickExempt = []string{h.home + "/.config/herdr"}
	for p := range want {
		h.config.Picks = append(h.config.Picks, p)
	}
	h.config.Program, h.config.Args = "picks.sh", []string{good, good}
	write(t, h.programs+"/picks.sh", pickScript, 0700)
	bx := startBox(t, h.config, nil)
	first := await(t, h.data+"/boxes/"+boxID+"/home/first", bx.log)
	if first["inplace"] != "one" {
		t.Errorf("the folder that was given: inplace = %q", first["inplace"])
	}
	got := pickReport(t, h)
	for p, why := range want {
		if f := got[p]; f.Why != why || f.Given != (why == "") {
			t.Errorf("%s: %+v, want why %q", p, f, why)
		}
	}
	bx.process.Kill()
	<-bx.exited
}

// bubblewrap ends over an overlay it can't make, so the launcher finds out
// first: one bad folder is left out, and none is given if the overlay doesn't
// cut off the host's sockets. bwrap is stood in for by a script that fails on
// some argument.
func TestPickedFolderTrial(t *testing.T) {
	requireBwrap(t)
	for _, c := range []struct{ fails, good, bad string }{
		{"*/bad*", "", launch.FolderFailed},
		{"*box-probe*", launch.FolderUnsafe, launch.FolderUnsafe},
	} {
		h := newHost(t)
		good, bad := h.root+"/good", h.root+"/bad"
		write(t, good+"/inplace", "one", 0600)
		write(t, bad+"/inplace", "one", 0600)
		h.config.Bwrap = h.root + "/bwrap"
		write(t, h.config.Bwrap, "#!/usr/bin/bash\ncase \"$*\" in "+c.fails+") echo no >&2; exit 1;; esac\nexec /usr/bin/bwrap \"$@\"\n", 0700)
		h.config.Program, h.config.Args = "picks.sh", []string{good, good}
		write(t, h.programs+"/picks.sh", pickScript, 0700)
		h.config.Picks = []string{good, bad}
		bx := startBox(t, h.config, nil)
		await(t, h.data+"/boxes/"+boxID+"/home/first", bx.log)
		got := pickReport(t, h)
		if got[good].Why != c.good || got[bad].Why != c.bad {
			t.Errorf("with bwrap failing on %s: good %+v, bad %+v", c.fails, got[good], got[bad])
		}
		bx.process.Kill()
		<-bx.exited
	}
}

// A folder that doesn't answer is left behind, with the process that looks at
// it, and the box starts with the rest. Another box's home with a part that
// can't be read holds back only folders with files of more than one name.
func TestPickedFolderStuck(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	good, hung, linked := h.root+"/good", h.root+"/hung", h.root+"/linked"
	write(t, good+"/inplace", "one", 0600)
	write(t, hung+"/inplace", "one", 0600)
	write(t, linked+"/inplace", "one", 0600)
	if err := os.Link(linked+"/inplace", linked+"/twice"); err != nil {
		t.Fatal(err)
	}
	shut := h.data + "/boxes/other/home/shut"
	if err := os.Mkdir(shut, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(shut, 0700) })
	h.config.Program, h.config.Args = "picks.sh", []string{good, good}
	write(t, h.programs+"/picks.sh", pickScript, 0700)
	h.config.Picks = []string{good, hung, linked}
	began := time.Now()
	bx := startBox(t, h.config, nil)
	await(t, h.data+"/boxes/"+boxID+"/home/first", bx.log)
	if took := time.Since(began); took > 18*time.Second {
		t.Errorf("the box took %v to start", took)
	}
	got := pickReport(t, h)
	for p, why := range map[string]string{good: "", hung: launch.FolderSlow, linked: launch.FolderUnchecked} {
		if got[p].Why != why {
			t.Errorf("%s: %+v, want why %q\n%s", p, got[p], why, bx.log())
		}
	}
	bx.process.Kill()
	<-bx.exited
}
