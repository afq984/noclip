package escape

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"golang.org/x/sys/unix"
)

// bindScript runs as the box process: it looks, waits for the host to change
// the folder, and looks again. It holds the box's listener until it ends.
const bindScript = `#!/usr/bin/bash
cd "$HOME"
d=/host$1
look() {
	for f in inplace replaced deleted added sub/in; do
		printf '%s=%s\n' "$f" "$(cat "$d/$f" 2>/dev/null || echo none)"
	done
	printf 'reach=%s\n' "$(/run/noclip/bin/noclip-box-test escape-reach "$d" 2>&1)"
	printf 'write=%s\n' "$( (echo x >"$d/inplace") 2>&1 | grep -o 'Read-only file system')"
	printf 'create=%s\n' "$( (echo x >"$d/created") 2>&1 | grep -o 'Read-only file system')"
	printf 'move=%s\n' "$(mv "$d" /host/moved 2>&1 | grep -o 'Read-only file system\|busy')"
	printf 'link-out=%s\n' "$(cat "$d/out" >/dev/null 2>&1 && echo READ || echo nothing)"
	printf 'self-fds=%s\n' "$(for n in /proc/$$/fd/*; do readlink "$n"; done | grep -c -e picked -e /more/ -e box-bind)"
	printf 'other-fds=%s\n' "$(for n in /proc/[0-9]*/fd/*; do readlink "$n"; done 2>/dev/null | grep -c -e picked -e /more/ -e box-bind)"
	printf 'env=%s\n' "$(tr '\0' '\n' </proc/$$/environ | cut -d= -f1 | sort | tr '\n' ' ')"
}
look >first.new 2>&1; mv first.new first
until [ -e go ]; do sleep 0.05; done
look >second.new 2>&1; mv second.new second
sleep 3600
`

// reach says what a process gets of the socket s and the FIFO p in dir, which
// programs of the host's serve.
func reach(dir string) {
	got := "socket"
	if c, err := net.Dial("unix", dir+"/s"); err != nil {
		got = "no-socket"
	} else {
		c.Close()
	}
	if w, err := unix.Open(dir+"/p", unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0); err != nil {
		fmt.Println(got, "no-pipe")
	} else {
		unix.Write(w, []byte("from the box"))
		unix.Close(w)
		fmt.Println(got, "pipe")
	}
}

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

func bindReport(t *testing.T, h *host) map[string]launch.BindMount {
	t.Helper()
	b, err := os.ReadFile(launch.BindReportPath(h.run, boxID))
	if err != nil {
		t.Fatal(err)
	}
	var r launch.BindReport
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	got := map[string]launch.BindMount{}
	for _, f := range r.Mounts {
		got[f.Path] = f
	}
	return got
}

// A bind mount shows a box the host's folder as it is, sockets and pipes
// included, and lets it change nothing there. A folder that holds what no box
// may reach is left out.
func TestBindMount(t *testing.T) {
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
	listen(t, gnupg+"/S.gpg-agent")

	h.config.Program, h.config.Args = "bind.sh", []string{picked}
	write(t, h.programs+"/bind.sh", bindScript, 0700)
	h.config.Protected = append(h.config.Protected, gnupg)
	h.config.BindMounts = []launch.Bind{{Path: picked}, {Path: gnupg}, {Path: picked + "/sub"}}
	// Enough mounts that their descriptors pass 9.
	for i := range 12 {
		p := fmt.Sprintf("%s/more/%d", h.root, i)
		write(t, p+"/f", "", 0600)
		h.config.BindMounts = append(h.config.BindMounts, launch.Bind{Path: p})
	}
	bx := startBox(t, h.config, nil)
	out := h.data + "/boxes/" + boxID + "/home/"
	first := await(t, out+"first", bx.log)

	for p, f := range bindReport(t, h) {
		if p == gnupg && f.Why != launch.FolderProtected || p != gnupg && !f.Given {
			t.Fatalf("%s: %+v\n%s", p, f, bx.log())
		}
	}
	for k, want := range map[string]string{"inplace": "one", "replaced": "one", "deleted": "one", "added": "none", "sub/in": "one",
		"reach": "socket pipe", "write": "Read-only file system", "create": "Read-only file system",
		"link-out": "nothing", "self-fds": "0", "other-fds": "0", "env": "HOME PATH PWD"} {
		if first[k] != want {
			t.Errorf("%s = %q, want %q", k, first[k], want)
		}
	}
	got := make([]byte, 64)
	if n, _ := reader.Read(got); string(got[:n]) != "from the box" {
		t.Errorf("the host read %q from its pipe", got[:n])
	}

	// What the host changes is there at once.
	write(t, picked+"/inplace", "two", 0600)
	write(t, picked+"/new", "two", 0600)
	if err := os.Rename(picked+"/new", picked+"/replaced"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(picked + "/deleted"); err != nil {
		t.Fatal(err)
	}
	write(t, picked+"/added", "two", 0600)
	write(t, out+"go", "", 0600)
	second := await(t, out+"second", bx.log)
	for k, want := range map[string]string{"inplace": "two", "replaced": "two", "deleted": "none", "added": "two"} {
		if second[k] != want {
			t.Errorf("after the host's edits, %s = %q, want %q", k, second[k], want)
		}
	}
	bx.process.Kill()
	<-bx.exited
}

// A folder a box may not have, or can't be given, is left out; the box starts
// with the rest.
func TestBindMountLeftOut(t *testing.T) {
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
	h.config.BindExempt = []string{h.home + "/.config/herdr"}
	for p := range want {
		h.config.BindMounts = append(h.config.BindMounts, launch.Bind{Path: p})
	}
	h.config.Program, h.config.Args = "bind.sh", []string{good}
	write(t, h.programs+"/bind.sh", bindScript, 0700)
	bx := startBox(t, h.config, nil)
	first := await(t, h.data+"/boxes/"+boxID+"/home/first", bx.log)
	if first["inplace"] != "one" {
		t.Errorf("the folder that was given: inplace = %q", first["inplace"])
	}
	got := bindReport(t, h)
	for p, why := range want {
		if f := got[p]; f.Why != why || f.Given != (why == "") {
			t.Errorf("%s: %+v, want why %q", p, f, why)
		}
	}
	bx.process.Kill()
	<-bx.exited
}

// A folder that doesn't answer is left behind, with the process that looks at
// it, and the box starts with the rest. Another box's home with a part that
// can't be read holds back only folders with files of more than one name.
func TestBindMountStuck(t *testing.T) {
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
	h.config.Program, h.config.Args = "bind.sh", []string{good}
	write(t, h.programs+"/bind.sh", bindScript, 0700)
	h.config.BindMounts = []launch.Bind{{Path: good}, {Path: hung}, {Path: linked, Write: true}}
	began := time.Now()
	bx := startBox(t, h.config, nil)
	await(t, h.data+"/boxes/"+boxID+"/home/first", bx.log)
	if took := time.Since(began); took > 18*time.Second {
		t.Errorf("the box took %v to start", took)
	}
	got := bindReport(t, h)
	for p, why := range map[string]string{good: "", hung: launch.FolderSlow, linked: launch.FolderUnchecked} {
		if got[p].Why != why {
			t.Errorf("%s: %+v, want why %q\n%s", p, got[p], why, bx.log())
		}
	}
	bx.process.Kill()
	<-bx.exited
}

// A read-write mount lets a box change the folder. Mounts inside a folder come
// along, read-only in a read-only one. A folder that holds what a box must not
// write is left out of a read-write mount only.
func TestBindMountWrite(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	ro, rw, held := h.root+"/ro", h.root+"/rw", h.root+"/held"
	for _, dir := range []string{ro + "/disk", rw + "/disk", held + "/state", h.home + "/.config/herdr"} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(t, ro+"/top", "one", 0600)
	write(t, h.programs+"/write.sh", `#!/usr/bin/bash
cd "$HOME"
for d in /host$1 /host$2 /host$1/disk /host$2/disk; do
	printf '%s=%s %s\n' "${d#/host"$3"/}" "$(cat $d/in $d/top 2>/dev/null)" "$( (echo box >$d/made) 2>&1 | grep -o 'Read-only file system' || echo wrote)"
done >first.new
mv first.new first
sleep 3600
`, 0700)
	h.config.Program, h.config.Args = "write.sh", []string{ro, rw, h.root}
	herdr := h.home + "/.config/herdr"
	h.config.BindExempt = []string{herdr}
	h.config.Protected = append(h.config.Protected, herdr)
	h.config.BindMounts = []launch.Bind{{Path: ro}, {Path: rw, Write: true}, {Path: held}, {Path: herdr, Write: true}}
	bx := startBox(t, h.config, func(cmd *exec.Cmd) {
		// The stand-in host gets mounts inside the folders, and gives up the
		// capabilities that took before it launches.
		i := slices.Index(cmd.Args, "--")
		cmd.Args = append([]string{cmd.Args[0], "--user", "--map-current-user", "--mount", "--net", "--keep-caps", "--",
			"/usr/bin/bash", "-c", `set -e
for d in "$1" "$2"; do /usr/bin/mount -t tmpfs none "$d/disk"; echo disk >"$d/disk/in"; done
/usr/bin/mount --bind "$3" "$4"
shift 4
exec /usr/bin/setpriv --inh-caps=-all --ambient-caps=-all -- "$@"`, "bash", ro, rw, h.state, held + "/state"}, cmd.Args[i+1:]...)
	})
	out := h.data + "/boxes/" + boxID + "/home/"
	await(t, out+"first", bx.log)
	b, err := os.ReadFile(out + "first")
	if err != nil {
		t.Fatal(err)
	}
	want := "ro=one Read-only file system\nrw= wrote\nro/disk=disk Read-only file system\nrw/disk=disk wrote\n"
	if got := string(b); got != want {
		t.Errorf("the box saw\n%swant\n%s%s", got, want, bx.log())
	}
	if made, err := os.ReadFile(rw + "/made"); string(made) != "box\n" {
		t.Errorf("the host's file from the box: %q, %v", made, err)
	}
	got := bindReport(t, h)
	for p, why := range map[string]string{ro: "", rw: "", held: launch.FolderProtected, herdr: launch.FolderProtected} {
		if got[p].Why != why {
			t.Errorf("%s: %+v, want why %q\n%s", p, got[p], why, bx.log())
		}
	}
	bx.process.Kill()
	<-bx.exited
}
