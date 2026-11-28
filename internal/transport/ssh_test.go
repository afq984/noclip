package transport_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/transport"
)

func TestSSHD(t *testing.T) {
	t.Run("quiet shell", func(t *testing.T) { testSSHD(t, "") })
	t.Run("banner shell", func(t *testing.T) { testSSHD(t, "synthetic login banner\nunterminated startup output: ") })
}

func testSSHD(t *testing.T, banner string) {
	t.Helper()
	m := newMachine(t)
	sshd, e := exec.LookPath("sshd")
	if e != nil {
		t.Fatal(e)
	}
	sshd, e = filepath.Abs(sshd)
	if e != nil {
		t.Fatal(e)
	}
	dir := temp(t)
	const user = "noclip-test"
	loginShell := "/bin/sh"
	if banner != "" {
		loginShell = filepath.Join(dir, "banner-shell")
		script := "#!/bin/sh\nprintf '%s' " + shquote(banner) + "\nexec /bin/sh \"$@\"\n"
		if err := os.WriteFile(loginShell, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	agent, e := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "agent.sock"), Net: "unix"})
	if e != nil {
		t.Fatal(e)
	}
	defer agent.Close()
	t.Setenv("SSH_AUTH_SOCK", agent.Addr().String())
	for _, name := range []string{"host", "user"} {
		cmd := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", dir+"/"+name)
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("keygen: %v %s", e, out)
		}
	}
	pub, e := os.ReadFile(dir + "/user.pub")
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(dir+"/authorized_keys", pub, 0600); e != nil {
		t.Fatal(e)
	}
	// OpenSSH selects the shell, working directory, and HOME from passwd
	// before ForceCommand runs. Give its namespace a private login account.
	for name, body := range map[string]string{
		"passwd":        fmt.Sprintf("%s:x:%d:%d::%s:%s\n", user, os.Getuid(), os.Getgid(), m.home, loginShell),
		"group":         fmt.Sprintf("%s:x:%d:\n", user, os.Getgid()),
		"shadow":        "",
		"nsswitch.conf": "passwd: files\ngroup: files\nshadow: files\n",
	} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	forced := "exec /usr/bin/env"
	for _, entry := range m.env {
		if strings.HasPrefix(entry, "XDG_") {
			forced += " " + shquote(entry)
		}
	}
	forced += " /bin/sh -c \"$SSH_ORIGINAL_COMMAND\""
	config := fmt.Sprintf("HostKey %s/host\nAuthorizedKeysFile %s/authorized_keys\nPidFile %s/pid\nUsePAM no\nStrictModes no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nPubkeyAuthentication yes\nPermitRootLogin no\nPermitUserRC no\nAllowUsers %s\nLogLevel ERROR\nForceCommand %s\n", dir, dir, dir, user, forced)
	if e = os.WriteFile(dir+"/sshd_config", []byte(config), 0600); e != nil {
		t.Fatal(e)
	}
	// Run sshd over stdio. The namespace ties its children to the proxy and
	// hides shell startup files, including the system-wide sshrc.
	args := append([]string{"/usr/bin/env", "-i"}, m.env...)
	args = append(args, "/usr/bin/bwrap", "--die-with-parent", "--unshare-user", "--unshare-pid",
		"--ro-bind", "/", "/", "--proc", "/proc", "--dev-bind", "/dev", "/dev",
		"--tmpfs", "/home", "--tmpfs", "/etc/ssh",
		"--bind", dir, dir, "--bind", m.home, m.home, "--chdir", m.home)
	for _, name := range []string{"passwd", "group", "shadow", "nsswitch.conf"} {
		args = append(args, "--ro-bind", filepath.Join(dir, name), filepath.Join("/etc", name))
	}
	args = append(args, "--", sshd, "-i", "-e", "-f", dir+"/sshd_config")
	proxy := "#!/bin/sh\nexec"
	for _, arg := range args {
		proxy += " " + shquote(arg)
	}
	if e = os.WriteFile(dir+"/proxy", []byte(proxy+"\n"), 0700); e != nil {
		t.Fatal(e)
	}
	sshConfig := fmt.Sprintf("Host isolated\n HostName localhost\n User %s\n IdentityFile %s/user\n IdentitiesOnly yes\n IdentityAgent none\n UserKnownHostsFile %s/known_hosts\n GlobalKnownHostsFile /dev/null\n StrictHostKeyChecking accept-new\n BatchMode yes\n ConnectTimeout 5\n ProxyCommand %s/proxy\n ControlPath %s/control\n", user, dir, dir, dir, dir)
	if e = os.WriteFile(dir+"/ssh_config", []byte(sshConfig), 0600); e != nil {
		t.Fatal(e)
	}
	ssh := append([]string{"/usr/bin/env", "-i"}, m.env...)
	ssh = append(ssh, "ssh", "-F", dir+"/ssh_config")
	login := exec.Command(ssh[0], append(ssh[1:], "isolated", `printf '%s\n' "$HOME" "$PWD" "$SHELL"; test -z "${SSH_AUTH_SOCK-}"`)...)
	login.Stderr = os.Stderr
	if out, err := login.Output(); err != nil || string(out) != banner+m.home+"\n"+m.home+"\n"+loginShell+"\n" {
		t.Fatalf("isolated ssh login: %v, %q", err, out)
	}
	for _, master := range []bool{false, true} {
		t.Run(fmt.Sprintf("ControlMaster=%t", master), func(t *testing.T) {
			// Separate cache directories make both modes measure cold and warm upload.
			cache := m.home + "/.cache/noclip"
			if e := os.RemoveAll(cache); e != nil {
				t.Fatal(e)
			}
			if master {
				log, e := os.Create(dir + "/master.log")
				if e != nil {
					t.Fatal(e)
				}
				masterStart := time.Now()
				cmd := exec.Command(ssh[0], append(ssh[1:], "-M", "-N", "isolated")...)
				cmd.Stdout = log
				cmd.Stderr = log
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				if e = cmd.Start(); e != nil {
					log.Close()
					t.Fatal(e)
				}
				t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); cmd.Wait(); log.Close() })
				deadline := time.Now().Add(5 * time.Second)
				for {
					if _, e = os.Stat(dir + "/control"); e == nil {
						break
					}
					if time.Now().After(deadline) {
						data, _ := os.ReadFile(dir + "/master.log")
						t.Fatalf("control master startup: %s", data)
					}
					time.Sleep(20 * time.Millisecond)
				}
				t.Logf("ControlMaster setup %s", time.Since(masterStart))
			}
			cfg := m.cfg
			cfg.Target = "isolated"
			if banner != "" {
				cfg.Binaries = map[string]string{"linux/amd64": cfg.Binary}
				cfg.Binary = ""
			}
			cfg.Prefix = append(ssh, "-o", "ControlMaster=no", "isolated")
			c, cold := connect(t, cfg)
			if !cold.Uploaded {
				t.Fatal("cold ssh connect did not upload")
			}
			t.Logf("cold connect %s", cold.Duration)
			roundTrips(t, c)
			exerciseWatch(t, c, m.home)
			exerciseTail(t, c, m.home)
			c.Close()
			warmClient, warm := connect(t, cfg)
			if warm.Uploaded {
				t.Fatal("warm ssh connect uploaded")
			}
			t.Logf("warm connect %s", warm.Duration)
			watch := open(t, warmClient, "herdr.watch", map[string]any{})
			if !contains("snapshot")(recv(t, watch).Data) {
				t.Fatal("snapshot missing")
			}
			if e = warmClient.Kill(); e != nil {
				t.Fatal(e)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for {
				_, e = watch.Recv(ctx)
				if e != nil {
					break
				}
			}
			if !errors.Is(e, transport.ErrDisconnected) {
				t.Fatalf("ssh disconnect: %v", e)
			}
			recovered, _ := connect(t, cfg)
			watch2 := open(t, recovered, "herdr.watch", map[string]any{})
			if !contains("snapshot")(recv(t, watch2).Data) {
				t.Fatal("ssh reconnect missing fresh snapshot")
			}
		})
	}
	if err := agent.SetDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if conn, err := agent.AcceptUnix(); err == nil {
		conn.Close()
		t.Fatal("the ssh client contacted the inherited agent")
	} else if !os.IsTimeout(err) {
		t.Fatal(err)
	}
}
func shquote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
