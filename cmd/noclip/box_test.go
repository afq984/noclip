package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/testherdr"
	"golang.org/x/sys/unix"
)

// A copy of this test binary under this name stands in for the box process.
const standIn = "noclip-box-stand-in"

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == standIn {
		boxStandIn()
		return
	}
	os.Exit(m.Run())
}

// boxStandIn accepts the hub's connection on descriptor 3, reads a path, and
// answers with the box's host name and that file's contents.
func boxStandIn() {
	f := os.NewFile(3, "box.sock")
	ln, err := net.FileListener(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	f.Close()
	conn, err := ln.Accept()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var path string
	json.NewDecoder(conn).Decode(&path)
	b, err := os.ReadFile(path)
	host, _ := os.Hostname()
	json.NewEncoder(conn).Encode(map[string]string{"host": host, "read": string(b), "error": fmt.Sprint(err)})
	conn.Close()
	ln.Close()
}

func writeBoxSettings(t *testing.T, configHome, id string, s launch.Settings) {
	t.Helper()
	b, _ := json.Marshal(s)
	if err := os.MkdirAll(configHome+"/noclip/boxes", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configHome+"/noclip/boxes/"+id+".json", b, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestBoxConfig(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"HOME": home, "XDG_RUNTIME_DIR": "/run/user/7", "XDG_STATE_HOME": "/s", "SSH_AUTH_SOCK": "/tmp/ssh-x/agent.1"}
	getenv := func(k string) string { return env[k] }
	writeBoxSettings(t, home+"/.config", "b1", launch.Settings{Program: "noclip-box-1", Harnesses: []string{"claude"},
		Picks: []string{}, State: "/s/noclip", Protect: []string{home + "/hub.sock"}})
	c, err := boxConfig([]string{"start", "b1"}, getenv)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != "b1" || c.Home != home || c.Runtime != "/run/user/7" || c.State != "/s/noclip" ||
		c.Data != home+"/.local/share/noclip" || c.Programs != home+"/.local/share/noclip/box-programs" ||
		c.Program != "noclip-box-1" || c.Bwrap != "/usr/bin/bwrap" || len(c.Args) != 0 ||
		!slices.Equal(c.Harnesses, []string{"claude"}) ||
		!slices.Equal(c.Protected, []string{home + "/.config/noclip", home + "/.config/herdr", home + "/.gnupg", "/tmp/ssh-x/agent.1", home + "/hub.sock"}) {
		t.Errorf("config = %+v", c)
	}
	for _, args := range [][]string{nil, {"stop", "b1"}, {"start"}, {"start", "b1", "b2"}, {"start", "--program", "p", "b1"}, {"start", "../b1"}} {
		if _, err := boxConfig(args, getenv); err == nil {
			t.Errorf("boxConfig(%q) accepted", args)
		}
	}
	if _, err := boxConfig([]string{"start", "b2"}, getenv); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("boxConfig without settings = %v", err)
	}
	writeBoxSettings(t, home+"/.config", "b3", launch.Settings{Program: "p", Harnesses: []string{}, Picks: []string{home + "/src"},
		State: "/s/noclip", Protect: []string{}})
	if _, err := boxConfig([]string{"start", "b3"}, getenv); err == nil || !strings.Contains(err.Error(), "not yet implemented") {
		t.Errorf("boxConfig with a picked folder = %v", err)
	}
	delete(env, "XDG_RUNTIME_DIR")
	if _, err := boxConfig([]string{"start", "b1"}, getenv); err == nil {
		t.Error("boxConfig accepted a missing runtime folder")
	}
}

// A configured instance, started with the unit's own command, reaches the
// box process's handshake on descriptor 3, with a harness from the table.
// Paths with spaces, % and newlines, here in the home, pass through
// untouched.
func TestBoxStartUnit(t *testing.T) {
	if out, err := exec.Command("/usr/bin/bwrap", "--unshare-user", "--unshare-pid", "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
		t.Fatalf("boxes need /usr/bin/bwrap and unprivileged user and PID namespaces: %v: %s", err, out)
	}
	noclip, err := os.ReadFile(testherdr.RequireBinary(t, "NOCLIP_BIN"))
	if err != nil {
		t.Fatal(err)
	}
	unit, err := os.ReadFile(testherdr.Binary("NOCLIP_BOX_UNIT"))
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("/tmp", "nbu")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	home := root + "/home dir %i %h\nline"
	versions := home + "/.local/share/claude/versions"
	for path, content := range map[string][]byte{home + "/.local/bin/noclip": noclip,
		home + "/.local/share/noclip/box-programs/" + standIn: self, versions + "/1.0": []byte("harness\n")} {
		os.MkdirAll(filepath.Dir(path), 0700)
		if err := os.WriteFile(path, content, 0700); err != nil {
			t.Fatal(err)
		}
	}
	os.Mkdir(root+"/run", 0700)
	if err := os.Symlink("../share/claude/versions/1.0", home+"/.local/bin/claude"); err != nil {
		t.Fatal(err)
	}
	writeBoxSettings(t, home+"/.config", "u1", launch.Settings{Program: standIn, Harnesses: []string{"claude"}, Picks: []string{},
		State: home + "/.local/state/noclip", Protect: []string{}})

	// The unit's command, split into words, then with its specifiers filled
	// in, as systemd does.
	var argv []string
	for _, line := range strings.Split(string(unit), "\n") {
		if cmd, ok := strings.CutPrefix(line, "ExecStart="); ok {
			for _, word := range strings.Fields(cmd) {
				if strings.Contains(strings.NewReplacer("%h", "", "%i", "").Replace(word), "%") {
					t.Fatalf("unexpected specifier in %q", cmd)
				}
				argv = append(argv, strings.NewReplacer("%h", home, "%i", "u1").Replace(word))
			}
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	unix.Fstat(int(w.Fd()), &st)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.Env = []string{"HOME=" + home, "XDG_RUNTIME_DIR=" + root + "/run", "PATH=/usr/bin:/bin",
		fmt.Sprintf("JOURNAL_STREAM=%d:%d", st.Dev, st.Ino)}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	var log strings.Builder
	logged := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			log.WriteString(sc.Text() + "\n")
		}
		close(logged)
	}()
	var conn net.Conn
	for deadline := time.Now().Add(20 * time.Second); conn == nil && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		conn, _ = net.Dial("unix", launch.SocketPath(root+"/run", "u1"))
	}
	if conn == nil {
		cmd.Process.Kill()
		cmd.Wait()
		<-logged
		t.Fatalf("box.sock never answered: %s", log.String())
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Minute))
	json.NewEncoder(conn).Encode(versions + "/1.0")
	var reply map[string]string
	if err := json.NewDecoder(conn).Decode(&reply); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	err = cmd.Wait()
	<-logged
	if err != nil || reply["host"] != "u1" || reply["read"] != "harness\n" {
		t.Fatalf("box: %v %v\n%s", err, reply, log.String())
	}
}
