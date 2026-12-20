package escape

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"golang.org/x/sys/unix"
)

// The stand-in host's fixture: a tmpfs of its own at /etc, a system folder
// the box gets read-only, with a test-owned file below it that the host can
// write, so the read-only bind alone explains EROFS inside. The host's later
// mount goes over fixtureDir.
const (
	fixtureDir  = "/etc/noclip-test"
	fixtureFile = fixtureDir + "/fixture"
)

// launchShared is the launch without its private step, for the positive
// control: the same checks and the same bubblewrap command, in the caller's
// mount namespace, whose mounts propagate.
func launchShared(c launch.Config) error {
	// Descriptor 3 holds /dev/null until the listener takes it, as in the
	// launcher; the open may itself return 3, the lowest free descriptor.
	null, err := unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err == nil && null != 3 {
		err = unix.Dup3(null, 3, 0)
	}
	if err != nil {
		return err
	}
	args, fds, err := launch.Prepare(c)
	if err != nil {
		return err
	}
	ln, err := launch.Listen(c.Runtime, c.ID)
	if err == nil {
		err = unix.Dup3(ln, 3, 0)
	}
	if err == nil {
		err = unix.CloseRange(4, math.MaxUint32, unix.CLOSE_RANGE_CLOEXEC)
	}
	for _, fd := range fds {
		if err == nil {
			_, err = unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0)
		}
	}
	if err != nil {
		return err
	}
	return unix.Exec(c.Bwrap, args, nil)
}

// hostnsMain is the host's stand-in, in a user and mount namespace whose
// mounts are shared, as systemd makes the host's, holding every capability
// there. It mounts its fixture, starts launcher (escape-launch, or
// escape-launch-shared for the control) with no capabilities, as the box's
// unit does, then answers lines on its input:
//   - "mount" mounts a tmpfs with a marker below the box's home, at
//     later/marker, and one over fixtureDir, with its own fixture file;
//   - "observe" reports what the host sees through those mounts;
//   - "unmount" removes them, then reports the original fixture file, and
//     writes it without creating it;
//   - "wait" waits for the launcher to end.
//
// With premount, the mount over fixtureDir comes before the launcher starts.
func hostnsMain(launcher, config, boxHome string, premount bool) {
	reply := func(format string, a ...any) { fmt.Printf(format+"\n", a...) }
	show := func(p string) {
		b, err := os.ReadFile(p)
		reply("%s=%q %v", p, b, err)
	}
	mount := func(dir, file, content string) error {
		if err := unix.Mount("later", dir, "tmpfs", 0, ""); err != nil {
			return err
		}
		return os.WriteFile(dir+"/"+file, []byte(content), 0600)
	}
	err := unix.Mount("fixture", "/etc", "tmpfs", 0, "")
	if err == nil {
		// The launcher needs a resolver file.
		err = os.WriteFile("/etc/resolv.conf", nil, 0644)
	}
	if err == nil {
		err = os.Mkdir(fixtureDir, 0700)
	}
	if err == nil {
		err = os.WriteFile(fixtureFile, []byte("original fixture\n"), 0600)
	}
	if err == nil && premount {
		err = mount(fixtureDir, "fixture", "etc marker\n")
	}
	if err != nil {
		reply("fixture: %v", err)
		os.Exit(1)
	}
	var c launch.Config
	json.Unmarshal([]byte(config), &c)
	log, _ := os.Create(c.Runtime + "/../launcher.log")
	cmd := exec.Command("/usr/bin/setpriv", "--inh-caps=-all", "--ambient-caps=-all", "--", self(), launcher, config)
	cmd.Stdout, cmd.Stderr = log, log
	// The Go runtime leaves descriptor 3 free, so the control's handling of it
	// is exercised as the launcher's is in TestHandoff.
	cmd.Env = append(os.Environ(), "GODEBUG=containermaxprocs=0")
	if err := cmd.Start(); err != nil {
		reply("start: %v", err)
		os.Exit(1)
	}
	// The exit status arrives once; afterwards the closed channel answers.
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait(); close(exited) }()
	reply("started")
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		switch in.Text() {
		case "mount":
			err := mount(boxHome+"/later", "marker", "home marker\n")
			if err == nil {
				err = mount(fixtureDir, "fixture", "etc marker\n")
			}
			reply("mounted %v", err)
		case "observe":
			for _, p := range []string{fixtureFile, boxHome + "/later/marker", boxHome + "/later/from-box"} {
				show(p)
			}
		case "unmount":
			err := unix.Unmount(fixtureDir, 0)
			if err == nil {
				err = unix.Unmount(boxHome+"/later", 0)
			}
			reply("unmounted %v", err)
			show(fixtureFile)
			f, err := os.OpenFile(fixtureFile, os.O_WRONLY|os.O_TRUNC, 0)
			if err == nil {
				_, err = f.WriteString("host\n")
				f.Close()
			}
			reply("host write %v", err)
			show(fixtureFile)
		case "wait":
			select {
			case err := <-exited:
				reply("exited %v", err)
			case <-time.After(20 * time.Second):
				reply("exited never")
			}
		}
	}
	cmd.Process.Signal(unix.SIGTERM)
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
	}
	os.Exit(0)
}

// hostns is a running stand-in host.
type hostns struct {
	in  io.WriteCloser
	out *bufio.Reader
	cmd *exec.Cmd
}

func startHostns(t *testing.T, launcher string, c launch.Config, boxHome string, premount bool) *hostns {
	t.Helper()
	b, _ := json.Marshal(c)
	cmd := exec.Command("/usr/bin/unshare", "--user", "--map-current-user", "--mount", "--propagation", "shared", "--keep-caps",
		self(), "escape-hostns", launcher, string(b), boxHome, fmt.Sprint(premount))
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &hostns{in, bufio.NewReader(out), cmd}
	t.Cleanup(func() { in.Close(); cmd.Wait() })
	if line := h.read(t); line != "started" {
		t.Fatalf("stand-in host: %q", line)
	}
	return h
}

func (h *hostns) read(t *testing.T) string {
	t.Helper()
	line, err := h.out.ReadString('\n')
	if err != nil {
		t.Fatalf("stand-in host: %v %q", err, line)
	}
	return strings.TrimSuffix(line, "\n")
}

func (h *hostns) ask(t *testing.T, line string, replies int) string {
	t.Helper()
	fmt.Fprintln(h.in, line)
	var got []string
	for range replies {
		got = append(got, h.read(t))
	}
	return strings.Join(got, "\n") + "\n"
}

// inBox runs a shell script as a child of the box process, under start ID
// id, and returns its output and error. The script must exit 0.
func inBox(t *testing.T, b *client.Box, id uint64, home, script string) string {
	t.Helper()
	ctx := testContext(t)
	p, err := b.Start(ctx, id, client.Command{Args: []string{"/bin/sh", "-c", script},
		Env: []string{"HOME=" + home, "PATH=/usr/bin:/bin"}}, nil)
	if err != nil {
		t.Fatalf("starting the script: %v", err)
	}
	s := until(t, ctx, b, exited(p))
	out := string(readAll(t, ctx, b, p, "stdout", 0)) + string(readAll(t, ctx, b, p, "stderr", 0))
	if e := process(s, p).Exit; *e != 0 {
		t.Fatalf("the script exited with %d: %s", *e, out)
	}
	return out
}

// Host mounts made after a box starts, below its home and below the
// read-only /etc, never reach it: the launcher runs in a mount namespace of
// its own, with every mount private. The box keeps its views of the
// original files, before and after; it can't write the fixture, which the
// host can, nor reach a file that exists only on the host's later home
// mount; and its home write stays in its own home. The positive control,
// the same launch without that step, shows both mounts in the box and the
// host seeing the box's writes. A mount below /etc made before the start is
// refused.
func TestPropagation(t *testing.T) {
	requireBwrap(t)
	before := `echo "etc: $(cat ` + fixtureFile + ` 2>&1)"
echo "home: $(cat "$HOME/later/original" 2>&1)"
`
	after := before + `echo "home marker: $(cat "$HOME/later/marker" 2>&1)"
echo "mounts: $(grep -c -F -e " $HOME/later " -e " ` + fixtureDir + ` " /proc/self/mountinfo)"
echo "etc write: $( (echo box > ` + fixtureFile + `) 2>&1 && echo ok)"
echo "home marker write: $(echo box | dd of="$HOME/later/marker" conv=nocreat status=none 2>&1 && echo ok)"
echo "home write: $( (echo box > "$HOME/later/from-box") 2>&1 && echo ok)"
`
	cases := []struct {
		name, launcher string
		inside         []string // what the box reports after the host's mounts, in order
		host           []string // what the host sees through its mounts
		fromBox        string   // the box's home write, in the box's home folder on the host
	}{
		{"private", "escape-launch",
			[]string{"etc: original fixture\n", "home: home original\n", "home marker: cat: ", "No such file or directory\n",
				"mounts: 0\n", "etc write: ", "Read-only file system\n", "home marker write: dd: ", "No such file or directory\n",
				"home write: ok\n"},
			[]string{fixtureFile + `="etc marker\n" <nil>` + "\n", `/later/marker="home marker\n" <nil>` + "\n",
				`/later/from-box="" open `, "no such file or directory\n"},
			"box\n"},
		{"without the private step", "escape-launch-shared",
			[]string{"etc: etc marker\n", "home: cat: ", "No such file or directory\n", "home marker: home marker\n",
				"mounts: 2\n", "etc write: ok\n", "home marker write: ok\n", "home write: ok\n"},
			[]string{fixtureFile + `="box\n" <nil>` + "\n", `/later/marker="box\n" <nil>` + "\n",
				`/later/from-box="box\n" <nil>` + "\n"},
			""},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			c := h.config
			c.ID, c.Program, c.Args = fmt.Sprintf("p%d", i), realProgram, nil
			boxHome := h.data + "/boxes/" + c.ID + "/home"
			write(t, boxHome+"/later/original", "home original\n", 0600)
			hn := startHostns(t, tc.launcher, c, boxHome, false)
			// The handshake: the box process answers on its socket.
			ctx := testContext(t)
			b := client.New(launch.SocketPath(c.Runtime, c.ID), "")
			t.Cleanup(func() { b.Close() })
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if _, err := b.Watch(ctx, 0, 0); err == nil {
					break
				} else if time.Now().After(deadline) {
					log, _ := os.ReadFile(h.root + "/launcher.log")
					t.Fatalf("the box never answered: %v\nlauncher: %s", err, log)
				}
			}
			if got := inBox(t, b, 1, h.home, before); got != "etc: original fixture\nhome: home original\n" {
				t.Fatalf("inside the box before the host's mounts: %q", got)
			}
			if got := hn.ask(t, "mount", 1); got != "mounted <nil>\n" {
				t.Fatalf("host mounts: %s", got)
			}
			inside := inBox(t, b, 2, h.home, after)
			observed := hn.ask(t, "observe", 3)
			t.Logf("inside the box:\n%s\non the host:\n%s", inside, observed)
			checkOrder(t, "inside the box", inside, tc.inside)
			checkOrder(t, "on the host", observed, tc.host)
			// The fixture kept its original bytes and is writable outside.
			want := "unmounted <nil>\n" + fixtureFile + `="original fixture\n" <nil>` + "\nhost write <nil>\n" +
				fixtureFile + `="host\n" <nil>` + "\n"
			if got := hn.ask(t, "unmount", 4); got != want {
				t.Errorf("the fixture on the host: %q, want %q", got, want)
			}
			// The box's home folder on the host, below the host's later
			// mount: the original file, the box's own write in the private
			// case, and nothing created by the write without creation.
			for p, want := range map[string]string{"original": "home original\n", "from-box": tc.fromBox, "marker": ""} {
				b, err := os.ReadFile(boxHome + "/later/" + p)
				if want == "" && !errors.Is(err, fs.ErrNotExist) || want != "" && (err != nil || string(b) != want) {
					t.Errorf("%s in the box's home: %q %v, want %q", p, b, err, want)
				}
			}
		})
	}
	t.Run("a mount below /etc before the start", func(t *testing.T) {
		h := newHost(t)
		c := h.config
		c.ID, c.Program, c.Args = "p9", realProgram, nil
		hn := startHostns(t, "escape-launch", c, h.data+"/boxes/p9/home", true)
		if got := hn.ask(t, "wait", 1); got != "exited exit status 1\n" {
			t.Fatalf("launcher: %s", got)
		}
		log, _ := os.ReadFile(h.root + "/launcher.log")
		if want := "system folder /etc has a mount beneath it at " + fixtureDir; !strings.Contains(string(log), want) {
			t.Errorf("launcher log %q lacks %q", log, want)
		}
		for _, p := range []string{h.data + "/boxes/p9", h.state + "/boxes/p9"} {
			if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the refused box's folder %s: %v", p, err)
			}
		}
	})
}

// checkOrder requires each of want in text, in order.
func checkOrder(t *testing.T, where, text string, want []string) {
	t.Helper()
	rest := text
	for _, w := range want {
		i := strings.Index(rest, w)
		if i < 0 {
			t.Errorf("%s: %q lacks %q (in order)", where, text, w)
			return
		}
		rest = rest[i+len(w):]
	}
}
