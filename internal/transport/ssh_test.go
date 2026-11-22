package transport_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/transport"
)

func TestSSHD(t *testing.T) {
	if os.Getenv("NOCLIP_SSHD_TEST") != "1" {
		t.Skip("set NOCLIP_SSHD_TEST=1 for isolated real-sshd smoke test")
	}
	sshd, e := exec.LookPath("sshd")
	if e != nil {
		t.Fatal(e)
	}
	sshd, e = filepath.Abs(sshd)
	if e != nil {
		t.Fatal(e)
	}
	who, e := user.Current()
	if e != nil {
		t.Fatal(e)
	}
	m := newMachine(t)
	dir := temp(t)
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
	// sshd normally restores HOME from passwd. ForceCommand gives all remote
	// operations the same isolated machine HOME as the herdr fixture.
	forced := "/usr/bin/env -i"
	for _, v := range m.env {
		forced += " " + shquote(v)
	}
	forced += " /bin/sh -c \"$SSH_ORIGINAL_COMMAND\""
	config := fmt.Sprintf("HostKey %s/host\nAuthorizedKeysFile %s/authorized_keys\nPidFile %s/pid\nUsePAM no\nStrictModes no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nPubkeyAuthentication yes\nPermitRootLogin no\nAllowUsers %s\nLogLevel ERROR\nForceCommand %s\n", dir, dir, dir, who.Username, forced)
	if e = os.WriteFile(dir+"/sshd_config", []byte(config), 0600); e != nil {
		t.Fatal(e)
	}
	// ProxyCommand is an inetd sshd over stdio: no listening port. Record each
	// daemon PID so t.Cleanup also kills it if ssh exits before cleaning its proxy.
	proxy := "#!/bin/sh\necho $$ >> " + shquote(dir+"/sshd_pids") + "\nexec /usr/bin/env -i"
	for _, v := range m.env {
		proxy += " " + shquote(v)
	}
	proxy += " " + shquote(sshd) + " -i -e -f " + shquote(dir+"/sshd_config") + "\n"
	if e = os.WriteFile(dir+"/proxy", []byte(proxy), 0700); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		data, _ := os.ReadFile(dir + "/sshd_pids")
		for _, word := range strings.Fields(string(data)) {
			pid, e := strconv.Atoi(word)
			if e == nil {
				// Only signal a still-running daemon from this fixture, avoiding stale PIDs.
				cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
				if strings.Contains(string(cmdline), dir+"/sshd_config") {
					syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
	})
	sshConfig := fmt.Sprintf("Host isolated\n HostName localhost\n User %s\n IdentityFile %s/user\n IdentitiesOnly yes\n UserKnownHostsFile %s/known_hosts\n GlobalKnownHostsFile /dev/null\n StrictHostKeyChecking accept-new\n BatchMode yes\n ConnectTimeout 5\n ProxyCommand %s/proxy\n ControlPath %s/control\n", who.Username, dir, dir, dir, dir)
	if e = os.WriteFile(dir+"/ssh_config", []byte(sshConfig), 0600); e != nil {
		t.Fatal(e)
	}
	for _, master := range []bool{false, true} {
		t.Run(fmt.Sprintf("ControlMaster=%t", master), func(t *testing.T) {
			// Separate cache directories make both modes measure cold and warm upload.
			cache := m.home + "/.cache/noclip"
			if e := os.RemoveAll(cache); e != nil {
				t.Fatal(e)
			}
			prefix := []string{"ssh", "-F", dir + "/ssh_config", "-o", "ControlMaster=no"}
			if master {
				log, e := os.Create(dir + "/master.log")
				if e != nil {
					t.Fatal(e)
				}
				masterStart := time.Now()
				cmd := exec.Command("ssh", "-F", dir+"/ssh_config", "-M", "-N", "isolated")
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
			cfg.Prefix = append(prefix, "isolated")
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
}
func shquote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
