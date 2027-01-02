package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/testbin"
)

// Run Codex with isolated mounts, processes and networking.
func realAgentNamespace(t *testing.T) bool {
	t.Helper()
	if os.Getenv("NOCLIP_REALAGENT_INSIDE") == "1" {
		if exe, err := os.Executable(); err != nil || exe != "/opt/probe" {
			t.Fatalf("isolated test must run from its namespace mount: %q %v", exe, err)
		}
		return false
	}
	if os.Getenv("TEST_SRCDIR") == "" {
		t.Fatal("missing Bazel runfiles. Run the real-agent target with bazel test.")
	}
	dir, err := os.MkdirTemp("", "hub-real-agent-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Detached tracees can finish namespace teardown a moment after
		// bubblewrap returns. Retry a racing removal of the evidence mount.
		deadline := time.Now().Add(time.Second)
		for {
			err := os.RemoveAll(dir)
			if err == nil {
				return
			}
			if !errors.Is(err, syscall.ENOTEMPTY) || time.Now().After(deadline) {
				t.Errorf("remove isolated evidence directory: %v", err)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--die-with-parent", "--unshare-user", "--unshare-pid", "--unshare-net", "--unshare-ipc", "--unshare-uts", "--new-session",
		"--ro-bind", "/usr", "/usr", "--symlink", "usr/bin", "/bin", "--symlink", "usr/sbin", "/sbin",
		"--ro-bind", "/lib", "/lib", "--ro-bind", "/lib64", "/lib64", "--proc", "/proc", "--dev", "/dev",
		"--tmpfs", "/tmp", "--dir", "/home", "--dir", "/etc", "--dir", "/run", "--dir", "/opt",
		"--bind", dir, "/evidence", "--ro-bind", exe, "/opt/probe"}
	env := []string{"PATH=/usr/bin:/bin", "HOME=/tmp", "TMPDIR=/tmp", "TERM=xterm-256color", "NOCLIP_REALAGENT_INSIDE=1"}
	type binding struct{ key, path string }
	binaries := []binding{
		{"NOCLIP_CODEX_BIN", "/opt/codex-cli/bin/codex"},
		{"NOCLIP_CODEX_CODE_MODE_HOST", "/opt/codex-cli/bin/codex-code-mode-host"},
		{"NOCLIP_CODEX_EXEC_SERVER", "/opt/codex-cli/bin/codex-exec-server"},
		{"NOCLIP_CODEX_PACKAGE", "/opt/codex-cli/codex-package.json"},
		{"NOCLIP_CODEX_RG", "/opt/codex-cli/codex-path/rg"},
		{"NOCLIP_CODEX_BWRAP", "/opt/codex-cli/codex-resources/bwrap"},
	}
	for _, item := range binaries {
		path := testbin.Binary(item.key)
		if path == "" {
			t.Fatalf("%s must be a Bazel-pinned runfile", item.key)
		}
		path, err = filepath.Abs(path)
		if err != nil {
			t.Fatal(err)
		}
		args = append(args, "--ro-bind", path, item.path)
		env = append(env, item.key+"="+item.path)
	}
	if strings.HasPrefix(t.Name(), "TestInstalled") {
		u, err := user.Current()
		if err != nil {
			t.Fatal(err)
		}
		bin, err := filepath.EvalSymlinks(filepath.Join(u.HomeDir, ".local/bin/codex"))
		if err != nil {
			t.Fatal(err)
		}
		home, err := filepath.EvalSymlinks(u.HomeDir)
		if err != nil {
			t.Fatal(err)
		}
		release := filepath.Dir(filepath.Dir(bin))
		if bin != filepath.Join(release, "bin/codex") || filepath.Dir(release) != filepath.Join(home, ".codex/packages/standalone/releases") {
			t.Fatalf("%s isn't bin/codex of a standalone release", bin)
		}
		current := stdioHome + "/.codex/packages/standalone/current"
		args = append(args, "--ro-bind", release, current,
			"--symlink", current+"/bin/codex", stdioHome+"/.local/bin/codex")
	}
	pattern := strings.Split(t.Name(), "/")
	for i, name := range pattern {
		pattern[i] = "^" + regexp.QuoteMeta(name) + "$"
	}
	// Keep the test as bubblewrap's main child. Its exit tears down the PID
	// namespace, including detached descendants and the daemonized tracer.
	trace := "trace=connect,sendto,sendmsg,sendmmsg"
	args = append(args, "--chdir", "/tmp", "/usr/bin/strace", "-D", "-f")
	args = append(args, "-e", trace, "-s", "0", "-o", "/evidence/network.log", "/opt/probe", "-test.run="+strings.Join(pattern, "/"), "-test.v", "-test.timeout=90s")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err = cmd.Run()
	files, evidenceErr := os.ReadDir(dir)
	if evidenceErr != nil {
		t.Fatal(evidenceErr)
	}
	traceFound := false
	for _, file := range files {
		if !file.Type().IsRegular() {
			continue
		}
		name := file.Name()
		b, readErr := os.ReadFile(filepath.Join(dir, name))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if out := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); out != "" && len(b) > 0 {
			write(t, filepath.Join(out, t.Name(), name), b, 0600)
		}
		if name == "network.log" {
			traceFound = len(b) > 0
			if bad := nonLoopbackTraces(string(b)); len(bad) > 0 {
				t.Errorf("non-loopback network in network.log:\n%s", strings.Join(bad, "\n"))
			}
		}
	}
	if err != nil {
		t.Fatalf("isolated real-agent scenario: %v", err)
	}
	if !traceFound {
		t.Fatal("missing isolated network trace")
	}
	return true
}
