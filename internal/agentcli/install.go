package agentcli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/agentcli/hookjson"
	"github.com/afq984/noclip/internal/agentwire"
)

const claudeVersion = "2.1.330"
const agyVersion = "1.5.13"
const rewake = true

type fileRecord struct {
	Path     string        `json:"path"`
	Before   string        `json:"before,omitempty"`
	After    string        `json:"after,omitempty"`
	Backups  []string      `json:"backups,omitempty"`
	Original *originalFile `json:"original,omitempty"`
}
type originalFile struct {
	SHA    string `json:"sha,omitempty"`
	Backup string `json:"backup,omitempty"`
}

type manifest struct {
	Bin    string          `json:"bin"`
	Socket string          `json:"socket"`
	Files  []fileRecord    `json:"files"`
	Codex  json.RawMessage `json:"codex,omitempty"`
}
type edit struct {
	path          string
	before, after []byte
	mode          os.FileMode
	backup        string
}

// CodexIntegration keeps the Codex configuration parser out of the coordinator.
type CodexIntegration struct {
	Edit          func([]byte, []byte, string, string, bool, json.RawMessage) ([]byte, []byte, json.RawMessage, error)
	ValidLauncher func(string) bool
	Modes         func(context.Context) []CodexMode
}

type CodexMode struct {
	Machine  string `json:"machine"`
	Terminal string `json:"terminal"`
	Mode     string `json:"mode"`
}

type integrationOptions struct {
	claude, codex, agy, automatic bool
	backend                       CodexIntegration
}

var badLauncher = errors.New("bad_path: the Codex hook launcher path must contain only letters, digits, slash, dot, underscore or dash")
var badAgyLauncher = errors.New("bad_path: the Antigravity hook launcher path must contain only letters, digits, slash, dot, underscore or dash")

func Integrations(ctx context.Context, args []string, out, stderr io.Writer, codexSupport ...CodexIntegration) int {
	const usage = "integrations install|uninstall|status [--claude] [--codex] [--agy]"
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	op := args[0]
	flags := flag.NewFlagSet(op, flag.ContinueOnError)
	flags.SetOutput(stderr)
	var opts integrationOptions
	flags.BoolVar(&opts.claude, "claude", false, "Claude Code integration")
	flags.BoolVar(&opts.codex, "codex", false, "Codex integration")
	flags.BoolVar(&opts.agy, "agy", false, "Antigravity CLI integration")
	if len(codexSupport) > 0 {
		opts.backend = codexSupport[0]
	}
	var bin string
	var dryRun bool
	if op == "install" {
		flags.StringVar(&bin, "bin", executable(), "noclip binary path")
	}
	if op == "install" || op == "uninstall" {
		flags.BoolVar(&dryRun, "dry-run", false, "preview integration changes")
	}
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || opts.codex && opts.backend.Edit == nil {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	opts.automatic = !opts.claude && !opts.codex && !opts.agy
	if err := applyIntegrations(ctx, op, bin, dryRun, out, stderr, opts); err != nil {
		fmt.Fprintln(stderr, err)
		if errors.Is(err, badLauncher) || errors.Is(err, badAgyLauncher) {
			return 2
		}
		return 1
	}
	return 0
}

func integrations(ctx context.Context, op, bin string, dryRun bool, out, warnings io.Writer) error {
	return applyIntegrations(ctx, op, bin, dryRun, out, warnings, integrationOptions{claude: true})
}

func applyIntegrations(ctx context.Context, op, bin string, dryRun bool, out, warnings io.Writer, opts integrationOptions) error {

	launcher, err := filepath.Abs(agentwire.Launcher())
	if err != nil {
		return err
	}
	socket, err := filepath.Abs(agentwire.Socket())
	if err != nil {
		return err
	}
	dir := filepath.Dir(filepath.Dir(launcher))
	manifestPath := filepath.Join(dir, "integrations.json")
	userHome, homeErr := os.UserHomeDir()
	var agyHooks string
	if homeErr == nil && (opts.agy || opts.automatic) {
		agyHooks, err = filepath.Abs(filepath.Join(userHome, ".gemini", "config", "hooks.json"))
		if err != nil {
			return err
		}
	}

	settingsDir := os.Getenv("CLAUDE_CONFIG_DIR")
	if settingsDir == "" {
		if homeErr != nil {
			return homeErr
		}
		settingsDir = filepath.Join(userHome, ".claude")
	}
	settings, err := filepath.Abs(filepath.Join(settingsDir, "settings.json"))
	if err != nil {
		return err
	}
	switch op {
	case "install":
		bin, err = installBinary(bin, launcher)
		if err != nil {
			return err
		}
	case "uninstall", "status":
	default:
		return errors.New("unknown integrations command")
	}
	agyBinary := ""
	if opts.automatic || opts.agy && op != "uninstall" {
		agyBinary, _ = exec.LookPath("agy")
		if agyBinary == "" {
			agyBinary, _ = exec.LookPath("antigravity")
		}
	}
	if opts.automatic {
		_, claudeErr := exec.LookPath("claude")
		_, codexErr := exec.LookPath("codex")
		opts.claude = claudeErr == nil
		opts.codex = opts.backend.Edit != nil && codexErr == nil
		opts.agy = agyBinary != ""
		if op != "install" {
			if data, err := os.ReadFile(manifestPath); err == nil {
				var saved manifest
				if json.Unmarshal(data, &saved) == nil {
					opts.claude = opts.claude || saved.file(settings).Path != ""
					opts.codex = opts.codex || opts.backend.Edit != nil && len(saved.Codex) != 0
					opts.agy = opts.agy || saved.file(agyHooks).Path != ""
				}
			}
		}
		if !opts.claude && !opts.codex && !opts.agy {
			return errors.New("no supported agent installation found")
		}
	}

	const (
		launcherIndex = iota
		mcpIndex
		manifestIndex
	)
	paths := []edit{
		{path: launcher, mode: 0755}, {path: filepath.Join(dir, "claude-mcp.json"), mode: 0600}, {path: manifestPath, mode: 0600},
	}
	claudeIndex, codexIndex, agyIndex := -1, -1, -1
	if opts.claude {
		claudeIndex = len(paths)
		paths = append(paths, edit{path: settings, mode: 0600})
	}
	if opts.codex {
		if op == "install" && !opts.backend.ValidLauncher(launcher) {
			return badLauncher
		}
		home := os.Getenv("CODEX_HOME")
		if home == "" {
			userHome, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			home = filepath.Join(userHome, ".codex")
		}
		home, err = filepath.Abs(home)
		if err != nil {
			return err
		}
		codexIndex = len(paths)
		paths = append(paths, edit{path: filepath.Join(home, "hooks.json"), mode: 0600},
			edit{path: filepath.Join(home, "config.toml"), mode: 0600})
	}
	if opts.agy {
		if homeErr != nil {
			return homeErr
		}
		if op == "install" && !hookjson.ValidLauncher(launcher) {
			return badAgyLauncher
		}
		agyIndex = len(paths)
		paths = append(paths, edit{path: agyHooks, mode: 0600})
	}

	files, current, err := readIntegrations(op, paths)
	if err != nil {
		return err
	}
	if !dryRun && op != "status" {
		lock, err := lockIntegrations(ctx, dir)
		if err != nil {
			return err
		}
		defer lock.Close()
		files, current, err = readIntegrations(op, paths)
		if err != nil {
			return err
		}
		if op == "install" {
			bin, err = installBinary(bin, launcher)
			if err != nil {
				return err
			}
		}
	}

	for i := range files {
		files[i].after = files[i].before
	}
	next := manifest{Bin: current.Bin, Socket: current.Socket, Files: slices.Clone(current.Files), Codex: current.Codex}
	installing := op == "install"
	if installing {
		next.Bin, next.Socket = bin, socket
		files[launcherIndex].after = launcherText(bin)
	}
	wakeEnabled := false
	if opts.claude && op != "uninstall" {
		version, verified := claudeVersionStatus(ctx)
		wakeEnabled = rewake && verified
		if !verified {
			fmt.Fprintf(warnings, "warning: Claude Code %s (expected %s for asyncRewake)\n", version, claudeVersion)
		}
		if op == "status" {
			fmt.Fprintf(out, "claude: %s (expected %s)\n", version, claudeVersion)
		}
	}
	if opts.codex && op != "uninstall" {
		version, verified := versionStatus(ctx, "codex", "0.167.0")
		if !verified {
			fmt.Fprintf(warnings, "warning: Codex %s (expected 0.167.0)\n", version)
		}
		if op == "status" {
			fmt.Fprintf(out, "codex: %s (expected 0.167.0)\n", version)
			var modes []CodexMode
			if opts.backend.Modes != nil {
				modes = opts.backend.Modes(ctx)
			}
			if len(modes) == 0 {
				fmt.Fprintln(out, "codex mode: unknown")
			}
			for _, mode := range modes {
				fmt.Fprintf(out, "codex mode %s/%s: %s\n", mode.Machine, mode.Terminal, mode.Mode)
			}
		}

	}
	if opts.agy && op != "uninstall" {
		version, verified := "absent", false
		if agyBinary != "" {
			version, verified = versionStatus(ctx, agyBinary, agyVersion)
		}
		if !verified {
			fmt.Fprintf(warnings, "warning: Antigravity CLI %s (expected %s)\n", version, agyVersion)
		}
		if op == "status" {
			fmt.Fprintf(out, "agy: %s (expected %s)\n", version, agyVersion)
		}
	}
	if op == "status" {
		return status(out, files, launcher, socket, current, wakeEnabled, claudeIndex, codexIndex, agyIndex, opts.backend)
	}
	if opts.claude {
		data := files[claudeIndex].before
		legacy := filepath.Join(dir, "bin", "hub")
		if current.file(legacy).After != "" {
			next.Files = slices.DeleteFunc(next.Files, func(r fileRecord) bool { return r.Path == legacy })
			data, err = editSettings(data, legacy, false, false)
			if err != nil {
				return err
			}
		}
		files[claudeIndex].after, err = editSettings(data, launcher, installing, wakeEnabled)
		if err != nil {
			return err
		}
	}
	if opts.codex {
		hook, config := &files[codexIndex], &files[codexIndex+1]
		hook.after, config.after, next.Codex, err = opts.backend.Edit(hook.before, config.before, hook.path,
			launcher, installing, current.Codex)
		if err != nil {
			return err
		}
	}
	if opts.agy {
		hook := &files[agyIndex]
		hook.after, err = editAgyHooks(hook.before, launcher, installing)
		if err != nil {
			return fmt.Errorf("%s: %w", hook.path, err)
		}
	}

	stamp := time.Now().UnixMilli()
	for i := 3; i < len(files); i++ {
		e := &files[i]
		record := current.file(e.path)
		if !installing {
			if (i != agyIndex || e.after != nil) && record.Original != nil && record.After == sum(e.before) {
				if original, ok := restoreOriginal(e.path, record.Original); ok {
					e.after = original
				}
			}
			next.Files = slices.DeleteFunc(next.Files, func(r fileRecord) bool { return r.Path == e.path })
			continue
		}
		e.setBackup(stamp)
		if record.Path == "" {
			record = fileRecord{Path: e.path, Original: &originalFile{SHA: sum(e.before), Backup: e.backup}}
		} else if record.After != sum(e.before) {
			record.Original = nil
		}
		record.update(*e)
		next.setFile(record)
	}

	if opts.claude {
		files[mcpIndex].after = nil
		mcp := files[mcpIndex].path
		next.Files = slices.DeleteFunc(next.Files, func(r fileRecord) bool { return r.Path == mcp })
	}
	launcherEdit := &files[launcherIndex]
	switch {
	case installing:
		launcherEdit.setBackup(stamp)
		record := current.file(launcher)
		record.Path = launcher
		record.update(*launcherEdit)
		next.setFile(record)
	case !slices.ContainsFunc(next.Files, func(r fileRecord) bool { return r.Path != launcher }) && len(next.Codex) == 0:
		launcherEdit.after = nil
		next = manifest{}
	}
	if next.Bin == "" {
		files[manifestIndex].after = nil
	} else {
		files[manifestIndex].after, err = json.MarshalIndent(next, "", "  ")
		if err != nil {
			return err
		}
		files[manifestIndex].after = append(files[manifestIndex].after, '\n')
	}
	for i := range files {
		files[i].setBackup(stamp)
	}
	// Apply configuration before publishing the manifest that records it.
	files = append(slices.Delete(slices.Clone(files), manifestIndex, manifestIndex+1), files[manifestIndex])
	if dryRun || op == "install" {
		if err = previewIntegrations(out, files, launcher, dryRun); err != nil {
			return err
		}
	}
	if dryRun {
		lockPath := filepath.Join(dir, "integrations.lock")
		if _, err = os.Lstat(lockPath); errors.Is(err, os.ErrNotExist) {
			return describeEdit(out, "create", lockPath, 0600, 0)
		}
		return err
	}
	for _, e := range files {
		if !e.same() {
			if err = e.check(e.before); err != nil {
				return err
			}
		}
	}
	// Finish backups before making changes to any of the managed files.
	for _, e := range files {
		if e.backup != "" {
			if err = writeBackup(e.backup, e.before); err != nil {
				return err
			}
		}
	}
	var applied []edit
	for _, e := range files {
		if e.same() {
			continue
		}
		replaced, err := e.write(e.before, e.after)
		if replaced {
			applied = append(applied, e)
		}
		if err != nil {
			for _, prior := range slices.Backward(applied) {
				_, rollback := prior.write(prior.after, prior.before)
				err = errors.Join(err, rollback)
			}
			return err
		}
	}
	return nil
}

func (m manifest) file(path string) fileRecord {
	for _, record := range m.Files {
		if record.Path == path {
			return record
		}
	}
	return fileRecord{}
}

func (m *manifest) setFile(record fileRecord) {
	if i := slices.IndexFunc(m.Files, func(r fileRecord) bool { return r.Path == record.Path }); i >= 0 {
		m.Files[i] = record
	} else {
		m.Files = append(m.Files, record)
	}
}

func (r *fileRecord) update(e edit) {
	if r.After != sum(e.after) || !e.same() {
		r.Before, r.After = sum(e.before), sum(e.after)
	}
	if e.backup != "" {
		r.Backups = append(r.Backups, e.backup)
	}
}

func readIntegrations(op string, paths []edit) ([]edit, manifest, error) {
	files := slices.Clone(paths)
	for i := range files {
		if err := files[i].read(); err != nil {
			return nil, manifest{}, err
		}
	}
	var current manifest
	var parseErr error
	if raw := files[2].before; raw != nil {
		if parseErr = json.Unmarshal(raw, &current); parseErr != nil {
			current = manifest{}
		}
	}
	if op != "status" {
		for _, artifact := range files[:2] {
			if artifact.before != nil && current.file(artifact.path).After != sum(artifact.before) {
				return nil, manifest{}, fmt.Errorf("refusing to change %s: file does not match the integrations manifest", artifact.path)
			}
		}
	}
	if parseErr != nil && op == "install" {
		return nil, manifest{}, fmt.Errorf("invalid integrations manifest: %w", parseErr)
	}
	return files, current, nil
}

func installBinary(bin, launcher string) (string, error) {
	if bin == "" {
		return "", errors.New("missing noclip binary")
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		return "", err
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	conflict := fmt.Errorf("noclip executable resolves to the launcher at %s", launcher)
	if bin == launcher || exe == launcher {
		return "", conflict
	}
	info, err := os.Stat(bin)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return "", errors.New("noclip binary is not executable")
	}
	target, err := os.Stat(launcher)
	if errors.Is(err, os.ErrNotExist) {
		return bin, nil
	}
	if err != nil {
		return "", err
	}
	running, err := os.Stat(exe)
	if err != nil {
		return "", err
	}
	if os.SameFile(info, target) || os.SameFile(running, target) {
		return "", conflict
	}
	return bin, nil
}

func previewIntegrations(out io.Writer, files []edit, launcher string, dryRun bool) error {
	for _, e := range files {
		if e.same() {
			continue
		}
		switch {
		case e.before == nil:
			if err := describeEdit(out, "create", e.path, e.mode, len(e.after)); err != nil {
				return err
			}
		case e.path == launcher || !textFile(e.before) || !textFile(e.after):
			action, size := "replace", len(e.after)
			if e.after == nil {
				action, size = "remove", len(e.before)
			}
			if err := describeEdit(out, action, e.path, e.mode, size); err != nil {
				return err
			}
		default:
			if err := e.diff(out); err != nil {
				return err
			}
		}
		if dryRun && e.backup != "" {
			if err := describeEdit(out, "create", e.backup, 0600, len(e.before)); err != nil {
				return err
			}
		}
	}
	return nil
}

func describeEdit(out io.Writer, action, path string, mode os.FileMode, size int) error {
	_, err := fmt.Fprintf(out, "%s %s (mode %04o, %d bytes)\n", action, path, mode.Perm(), size)
	return err
}

func textFile(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for _, b := range data {
		if b == 0x7f || b < 0x20 && b != '\n' && b != '\r' && b != '\t' {
			return false
		}
	}
	return true
}

func launcherText(bin string) []byte {
	target := ShellQuote(bin)
	return []byte("#!/bin/sh\nif [ " + target + " -ef \"$0\" ]; then\n" +
		"  [ \"$1\" = hook ] && exit 0\n" +
		"  printf '%s\\n' 'noclip launcher points to itself' >&2\n  exit 1\nfi\n" +
		"exec " + target + " \"$@\"\n")
}

func restoreOriginal(path string, original *originalFile) ([]byte, bool) {
	if original.SHA == "" && original.Backup == "" {
		return nil, true
	}
	if !strings.HasPrefix(original.Backup, path+".noclip-backup-") || filepath.Dir(path) != filepath.Dir(original.Backup) {
		return nil, false
	}
	backup := edit{path: original.Backup}
	if err := backup.read(); err != nil || backup.before == nil || sum(backup.before) != original.SHA {
		return nil, false
	}
	return backup.before, true
}

func lockIntegrations(ctx context.Context, dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "integrations.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			lock.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			lock.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (e *edit) read() error {
	info, err := os.Lstat(e.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", e.path)
	}
	e.mode = info.Mode().Perm()
	e.before, err = os.ReadFile(e.path)
	return err
}

func (e edit) same() bool {
	return (e.before == nil) == (e.after == nil) && bytes.Equal(e.before, e.after)
}

func (e *edit) setBackup(stamp int64) {
	if e.same() || e.before == nil {
		return
	}
	for {
		path := fmt.Sprintf("%s.noclip-backup-%d", e.path, stamp)
		if _, err := os.Lstat(path); err != nil {
			e.backup = path
			return
		}
		stamp++
	}
}

func sum(data []byte) string {
	if data == nil {
		return ""
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// diff writes a unified diff without materializing settings outside their directory.
func (e edit) diff(out io.Writer) error {
	var b strings.Builder
	target := e.path
	if e.after == nil {
		target = "/dev/null"
	}
	fmt.Fprintf(&b, "--- %s\n+++ %s\n", e.path, target)
	before, after := diffLines(e.before), diffLines(e.after)
	// Bound LCS memory for large settings files. Strip unchanged edges first.
	prefix := 0
	for prefix < len(before) && prefix < len(after) && before[prefix] == after[prefix] {
		prefix++
	}
	before, after = before[prefix:], after[prefix:]
	for len(before) > 0 && len(after) > 0 && before[len(before)-1] == after[len(after)-1] {
		before, after = before[:len(before)-1], after[:len(after)-1]
	}
	a, z := len(before), len(after)
	stride := z + 1
	var matches []int
	if (a + 1) <= 1000000/stride {
		matches = make([]int, (a+1)*stride)
		for i := a - 1; i >= 0; i-- {
			for j := z - 1; j >= 0; j-- {
				if before[i] == after[j] {
					matches[i*stride+j] = 1 + matches[(i+1)*stride+j+1]
				} else {
					matches[i*stride+j] = max(matches[(i+1)*stride+j], matches[i*stride+j+1])
				}
			}
		}
	}
	for i, j := 0, 0; i < a || j < z; {
		if len(matches) > 0 && i < a && j < z && before[i] == after[j] {
			i++
			j++
			continue
		}
		old, new := i, j
		var changed strings.Builder
		for i < a || j < z {
			if len(matches) > 0 && i < a && j < z && before[i] == after[j] {
				break
			}
			if i < a && (j == z || len(matches) == 0 || matches[(i+1)*stride+j] >= matches[i*stride+j+1]) {
				diffLine(&changed, '-', before[i])
				i++
			} else {
				diffLine(&changed, '+', after[j])
				j++
			}
		}
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", prefix+old+min(1, i-old), i-old, prefix+new+min(1, j-new), j-new)
		b.WriteString(changed.String())
	}
	_, err := io.WriteString(out, b.String())
	return err
}

func diffLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.SplitAfter(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func diffLine(out *strings.Builder, kind byte, line string) {
	out.WriteByte(kind)
	out.WriteString(line)
	if !strings.HasSuffix(line, "\n") {
		out.WriteString("\n\\ No newline at end of file\n")
	}
}

func (e edit) check(want []byte) error {
	current := edit{path: e.path}
	if err := current.read(); err != nil {
		return err
	}
	if sum(want) != sum(current.before) {
		return fmt.Errorf("%s changed during integration update", e.path)
	}
	return nil
}

func writeBackup(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		os.Remove(path)
		return err
	}
	return syncDir(filepath.Dir(path))
}

func (e edit) write(before, after []byte) (bool, error) {
	dir := filepath.Dir(e.path)
	if after == nil {
		if err := e.check(before); err != nil {
			return false, err
		}
		if err := os.Remove(e.path); err != nil {
			return false, err
		}
		return true, syncDir(dir)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}
	f, err := os.CreateTemp(dir, ".noclip-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(e.mode); err == nil {
		if _, err = f.Write(after); err == nil {
			err = f.Sync()
		}
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return false, err
	}
	if err = e.check(before); err != nil {
		return false, err
	}
	if before == nil {
		// The link is exclusive even if a file appears after the checksum check.
		err = os.Link(f.Name(), e.path)
	} else {
		err = os.Rename(f.Name(), e.path)
	}
	if err != nil {
		return false, err
	}
	return true, syncDir(dir)
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func status(out io.Writer, files []edit, launcher, socket string, m manifest, wakeEnabled bool, claudeIndex, codexIndex, agyIndex int, codex CodexIntegration) error {
	var expectedHooks, expectedConfig []byte
	var codexErr error
	if codexIndex >= 0 {
		hooks, config := files[codexIndex], files[codexIndex+1]
		expectedHooks, expectedConfig, _, codexErr = codex.Edit(hooks.before, config.before, hooks.path, launcher, true, m.Codex)
	}
	for i, e := range files {
		if i == 1 {
			continue
		}
		state := "absent"
		if e.before != nil {
			record := m.file(e.path)
			state = "stale"
			switch {
			case i == agyIndex:
				want, err := editAgyHooks(e.before, launcher, true)
				state = "modified"
				if err == nil && record.After == sum(e.before) && bytes.Equal(e.before, want) {
					state = "current"
				}
			case i == 2:
				if m.Bin != "" && m.Socket == socket {
					state = "current"
				}
			case record.Path == "":
			case codexIndex >= 0 && i == codexIndex && (codexErr != nil || !bytes.Equal(e.before, expectedHooks)):
			case codexIndex >= 0 && i == codexIndex+1 && (codexErr != nil || !bytes.Equal(e.before, expectedConfig)):
			case record.After != sum(e.before):
				if i != codexIndex {
					state = "modified"
				}
			default:
				state = "current"
				switch i {
				case claudeIndex:
					want, err := editSettings(e.before, launcher, true, wakeEnabled)
					if err != nil || !bytes.Equal(want, e.before) {
						state = "stale"
					}
				case 0:
					if _, err := os.Stat(m.Bin); err != nil || !bytes.Equal(e.before, launcherText(m.Bin)) {
						state = "stale"
					}
				}
			}
		}
		fmt.Fprintf(out, "%s: %s\n", e.path, state)
	}
	return nil
}

func claudeVersionStatus(ctx context.Context) (string, bool) {
	return versionStatus(ctx, "claude", claudeVersion)
}

func versionStatus(ctx context.Context, executable, expected string) (string, bool) {
	ctx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	version, err := exec.CommandContext(ctx, executable, "--version").Output()
	if errors.Is(err, exec.ErrNotFound) {
		return "absent", false
	}
	if err != nil {
		return "version unavailable", false
	}
	actual := strings.TrimSpace(string(version))
	number := strings.TrimPrefix(actual, "codex-cli ")
	return actual, number == expected || strings.HasPrefix(number, expected+" ")
}
