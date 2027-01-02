package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/box/harness"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

// suggest is the feature of Codex that has it offer to install plugins that the user doesn't have.
// Those that are installed work without it. The hub refuses such an offer anyway, as it does all that
// Codex asks besides an approval.
//
// TODO(https://github.com/openai/codex/issues/68694): Codex reads and parses its whole catalog of
// plugins, which can be 200 MB, for nearly each request to the model. Once it keeps the catalog in
// memory, measure again what this saves, and take this stopgap out: suggest, WithoutSuggest,
// Start.NoSuggest and what the hub does with them.
const suggest = "tool_suggest"

// suggestWait is how long Codex can take to say whether it knows suggest. It takes about 10 ms.
var suggestWait = 5 * time.Second

// Suggest is whether the Codex in a home starts with suggest turned off.
type Suggest struct {
	File  string // which file that Codex is, or "" if it isn't known
	NoOff bool   // it can't be turned off, and naming it would end Codex at its start
}

// WithoutSuggest looks whether Codex can be started with suggest turned off. It is given what it said
// last, and says that again while Codex is the same file. An error means that it can't be told now.
var WithoutSuggest = ops.Func[Suggest, Suggest]{Name: "codex.withoutSuggest",
	Do: func(ctx context.Context, home string, had Suggest) (Suggest, error) {
		h, ok := harness.Lookup(harness.Codex)
		if !ok || !directory(home) {
			return Suggest{}, ErrInput
		}
		command := filepath.Join(home, h.Command)
		file, err := fileOf(command)
		if err != nil || file == had.File {
			return had, err
		}
		// It needs nothing of the user's for this, and gets a home and a folder of its own.
		dir, err := os.MkdirTemp("", "noclip-codex-")
		if err != nil {
			return Suggest{}, err
		}
		defer os.RemoveAll(dir)
		ctx, cancel := context.WithTimeout(ctx, suggestWait)
		defer cancel()
		// Not app-server with --help, which takes any name.
		cmd := exec.CommandContext(ctx, command, "--disable", suggest, "features", "list")
		cmd.Dir, cmd.Env = dir, []string{"HOME=" + dir, "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
		// It stays in the group of noclip-ops, which a box ends as one, and goes with what asked it.
		// Linux takes that to be the thread that started it.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		err = cmd.Run()
		if ctx.Err() != nil {
			return Suggest{}, fmt.Errorf("codex: no list of its features: %w", ctx.Err())
		}
		if exit, ok := errors.AsType[*exec.ExitError](err); err != nil && (!ok || !exit.Exited()) {
			return Suggest{}, err
		}
		if now, err := fileOf(command); err != nil || now != file {
			return Suggest{}, errors.Join(errors.New("codex: it was replaced meanwhile"), err)
		}
		return Suggest{File: file, NoOff: err != nil}, nil
	}}

// fileOf tells a file from others, and from itself once it's changed.
func fileOf(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	st := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d:%d:%d", st.Dev, st.Ino, info.Size(), info.ModTime().UnixNano()), nil
}
