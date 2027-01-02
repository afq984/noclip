package escape

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/testbin"
)

// The pinned Codex, installed as its installer does, runs in a box by the
// command noclip gives, and finds the programs beside it. Of the host's
// .codex, the box has its release's bin folder alone, read-only.
func TestCodexInBox(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	h.config.Harnesses = append(h.config.Harnesses, "codex")
	standalone := h.home + "/.codex/packages/standalone"
	release := standalone + "/releases/1.0"
	programs := map[string]string{"codex": "NOCLIP_CODEX_BIN", "codex-code-mode-host": "NOCLIP_CODEX_CODE_MODE_HOST",
		"codex-exec-server": "NOCLIP_CODEX_EXEC_SERVER"}
	for name, key := range programs {
		b, err := os.ReadFile(testbin.RequireBinary(t, key))
		if err != nil {
			t.Fatal(err)
		}
		write(t, release+"/bin/"+name, string(b), 0700)
	}
	write(t, release+"/codex-package.json", "{}", 0600)
	write(t, standalone+"/releases/0.9/bin/codex", "", 0700)
	write(t, h.home+"/.codex/auth.json", "the host's login", 0600)
	for link, target := range map[string]string{standalone + "/current": release, h.home + "/.local/bin/codex": standalone + "/current/bin/codex"} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	script := `cd "$(dirname "$(readlink -f "$HOME/.local/bin/codex")")"
for p in "$HOME/.codex/auth.json" ../../../../auth.json ../../../../../auth.json ../codex-package.json \
	"$HOME/.codex/packages/standalone/releases/0.9/bin/codex" ` + release + `/bin/codex; do
	[ -e "$p" ] && echo "reached $p"
done
ln -s "$HOME/.codex/auth.json" ../login; cat ../login 2>/dev/null && echo
{ true >new; } 2>/dev/null && echo "wrote new"
{ true >>codex; } 2>/dev/null && echo "opened codex to write"
rm -f codex-exec-server 2>/dev/null && echo "removed codex-exec-server"
mv ../bin ../moved 2>/dev/null && echo "moved bin"
true
`
	// A second start finds the link that the first made.
	// The proxy refuses at once what Codex would wait for, as there is no network.
	for run := range 2 {
		rb := h.startReal(t, boxID, nil)
		b := rb.client(t, "")
		ran := inBox(t, b, 1, h.home, `set -e
codex=$HOME/.local/bin/codex
"$codex" --version 2>/dev/null
bin=$(dirname "$(readlink -f "$codex")")
ls "$bin"; ls "$bin/.."; ls "$HOME/.codex/packages/standalone"
"$bin/codex-exec-server" --version 2>/dev/null
"$bin/codex-code-mode-host" --help | grep Usage
HTTPS_PROXY=http://127.0.0.1:9 strace -f -s 300 -e trace=%stat -o /tmp/trace "$codex" app-server --stdio </dev/null >/dev/null 2>&1
grep -o 'current/bin/codex-code-mode-host".*= .*' /tmp/trace | sed 's/".*=/ =/' | sort -u
`)
		lines := strings.Split(strings.TrimSpace(ran), "\n")
		version := strings.TrimPrefix(lines[0], "codex-cli ")
		want := "codex-cli " + version + "\ncodex\ncodex-code-mode-host\ncodex-exec-server\nbin\ncurrent\n" +
			"codex-exec-server " + version + "\nUsage: codex-code-mode-host [OPTIONS]\ncurrent/bin/codex-code-mode-host = 0"
		if version == lines[0] || strings.TrimSpace(ran) != want {
			t.Errorf("start %d: in the box:\n%s\nwant:\n%s", run, ran, want)
		}
		if got := inBox(t, b, 2, h.home, script); got != "" {
			t.Errorf("start %d: the box got out of its folder:\n%s", run, got)
		}
		rb.stop(t)
		gone(t, h.home) // bubblewrap, whose box could still answer
		if err := os.Remove(h.data + "/boxes/" + boxID + "/home/.codex/packages/standalone/current/login"); err != nil {
			t.Error("beside the mount is the box's own home:", err)
		}
		for name := range programs {
			if _, err := os.Stat(release + "/bin/" + name); err != nil {
				t.Error(err)
			}
		}
	}
	// On the host, the same script reaches and does all of it.
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = []string{"HOME=" + h.home, "PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	want := "reached " + h.home + "/.codex/auth.json\nreached ../../../../../auth.json\nreached ../codex-package.json\nreached " +
		standalone + "/releases/0.9/bin/codex\nreached " + release + "/bin/codex\nthe host's login\nwrote new\nopened codex to write\n" +
		"removed codex-exec-server\nmoved bin\n"
	if err != nil || string(out) != want {
		t.Errorf("on the host: %v\n%s\nwant:\n%s", err, out, want)
	}
}
