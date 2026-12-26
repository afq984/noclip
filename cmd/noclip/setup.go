package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/box/launch"
	"golang.org/x/sys/unix"
)

//go:embed noclip.service
var hubUnit []byte

func checkSetupUser(uid, euid int) error {
	if uid == 0 || euid != uid {
		return errors.New("run noclip setup as the hub user, without root or setuid privileges")
	}
	return nil
}

func setup(ctx context.Context) error {
	if err := checkSetupUser(os.Getuid(), os.Geteuid()); err != nil {
		return err
	}
	if status := resolverStatus(); status != "ok" {
		fmt.Fprintln(os.Stderr, "Warning:", status)
	}
	err := installForUser(ctx)
	// A shell without a user bus may still reach logind on the system bus.
	if ctx.Err() == nil {
		setupLinger(ctx)
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fmt.Println("Installed noclip and its user units. If the hub is running, restart it now with systemctl --user restart noclip.service")
	return nil
}

func installForUser(ctx context.Context) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	bin, err := setupDir(home, ".local", "bin")
	if err != nil {
		return fmt.Errorf("install noclip under %s: %w", home, err)
	}
	defer unix.Close(bin)
	config := xdg("XDG_CONFIG_HOME", ".config")
	units, err := setupDir(config, "systemd", "user")
	if err != nil {
		return fmt.Errorf("install user units under %s: %w", config, err)
	}
	defer unix.Close(units)
	// The path we started from may already name a different executable.
	exe, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		return err
	}
	if err := installSetupFiles(ctx, bin, units, exe); err != nil {
		return fmt.Errorf("noclip setup: %w", err)
	}
	return nil
}

// Like openPrivate, follow the root but no link beneath it. Create a
// missing root below the nearest existing owned folder.
func setupDir(root string, names ...string) (int, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return -1, fmt.Errorf("%q must be a clean absolute path", root)
	}
	for {
		fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err == unix.ENOENT && root != "/" {
			names = append([]string{filepath.Base(root)}, names...)
			root = filepath.Dir(root)
			continue
		}
		if err != nil {
			return -1, err
		}
		var st unix.Stat_t
		err = unix.Fstat(fd, &st)
		if err == nil && (st.Uid != uint32(os.Getuid()) || st.Mode&0022 != 0) {
			err = fmt.Errorf("%s must belong to you and allow only you to write", root)
		}
		if err != nil {
			unix.Close(fd)
			return -1, err
		}
		return openOwned(fd, root, false, unix.O_CREAT, names...)
	}
}

type setupFile struct {
	dir  int
	name string
	data []byte // nil for a marker whose presence alone matters
	mode uint32
}

// matches refuses unsafe entries even when they have the right contents.
func (s setupFile) matches() (bool, error) {
	flags := unix.O_RDONLY | unix.O_NONBLOCK
	if s.data == nil {
		flags = unix.O_PATH
	}
	fd, err := unix.Openat2(s.dir, s.name, &unix.OpenHow{
		Flags: uint64(flags | unix.O_CLOEXEC), Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err == unix.ENOENT {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	f := os.NewFile(uintptr(fd), s.name)
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return false, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Getuid()) || st.Nlink != 1 {
		return false, errors.New("expected a regular file with one name owned by you")
	}
	if s.data == nil {
		return true, nil
	}
	if st.Mode&07777 != s.mode || st.Size != int64(len(s.data)) {
		return false, nil
	}
	var buf [65536]byte
	for len(s.data) > 0 {
		part := buf[:min(len(buf), len(s.data))]
		if _, err := io.ReadFull(f, part); err != nil {
			return false, err
		}
		if !bytes.Equal(part, s.data[:len(part)]) {
			return false, nil
		}
		s.data = s.data[len(part):]
	}
	return true, nil
}

func installSetupFiles(ctx context.Context, bin, units int, exe []byte) error {
	// Serialize updates so one setup cannot clear another's pending reload.
	if err := unix.Flock(units, unix.LOCK_EX); err != nil {
		return fmt.Errorf("lock user unit folder: %w", err)
	}
	defer unix.Flock(units, unix.LOCK_UN)
	// Record the need for a reload before the first unit rename. If setup
	// stops or systemctl fails, even a retry with identical files reloads.
	pending := setupFile{units, ".noclip-reload-pending", nil, 0600}
	reload, err := pending.matches()
	if err != nil {
		return fmt.Errorf("%s: %w", pending.name, err)
	}
	var changes []setupFile
	for _, s := range []setupFile{
		{bin, "noclip", exe, 0700},
		{units, "noclip-box@.service", []byte(launch.UnitTemplate), 0600},
		{units, "noclip-host.service", []byte(launch.HostUnit), 0600},
		{units, "noclip.service", hubUnit, 0600},
	} {
		same, err := s.matches()
		if err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
		if !same {
			changes = append(changes, s)
		}
	}
	for _, s := range changes {
		if s.dir == units && !reload {
			if err := publish(units, units, pending.name, nil, 0600, unix.RENAME_NOREPLACE); err != nil {
				return fmt.Errorf("%s: %w", pending.name, err)
			}
			reload = true
		}
		if err := publish(s.dir, s.dir, s.name, s.data, s.mode, 0); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	if !reload {
		return nil
	}
	if _, err := setupCommand(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if err := unix.Unlinkat(units, pending.name, 0); err != nil {
		return fmt.Errorf("%s: %w", pending.name, err)
	}
	return syncDir(units)
}

func setupCommand(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w", cmd.String(), err)
	}
	return strings.TrimSpace(string(out)), nil
}

func setupLinger(ctx context.Context) {
	uid := strconv.Itoa(os.Getuid())
	check := func() string {
		out, err := setupCommand(ctx, "loginctl", "show-user", uid, "-p", "Linger")
		if ctx.Err() != nil {
			return ""
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return ""
		}
		if out != "Linger=yes" && out != "Linger=no" {
			fmt.Fprintf(os.Stderr, "unexpected loginctl reply %q\n", out)
		}
		return out
	}
	if check() == "Linger=yes" || ctx.Err() != nil {
		return
	}
	_, err := setupCommand(ctx, "loginctl", "enable-linger", uid, "--no-ask-password")
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	status := check()
	if status == "Linger=yes" || ctx.Err() != nil {
		return
	}
	warning := "could not verify linger"
	if status == "Linger=no" {
		warning = "linger is off"
	}
	account := uid
	if u, err := user.LookupId(uid); err == nil {
		account = u.Username
	}
	fmt.Fprintf(os.Stderr, "Warning: %s. Without linger, logging out stops the hub and boxes.\n", warning)
	fmt.Fprintf(os.Stderr, "Ask an administrator to run sudo loginctl enable-linger %s\n", account)
}

// For show, return a running invocation or, only on proved exit, "".
// Job and ControlGroup must be present even when empty.
func boxUnit(ctx context.Context, id, op, root string) (string, error) {
	if !launch.ValidID(id) {
		return "", errors.New("invalid box ID")
	}
	name := launch.UnitName(id)
	if op == "start" || op == "stop" || op == "reset-failed" {
		return setupCommand(ctx, "systemctl", "--user", op, name)
	}
	out, err := exec.CommandContext(ctx, "systemctl", "--user", "show", "--all", "-p", "Id,LoadState,ActiveState,SubState,Job,ControlGroup,InvocationID", name).Output()
	if err != nil {
		// The hub asks again and again. Whoever logs the error does so once.
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			err = fmt.Errorf("%w: %s", err, bytes.TrimSpace(exit.Stderr))
		}
		return "", fmt.Errorf("systemctl show: %w", err)
	}
	fields := make(map[string]string)
	for line := range strings.SplitSeq(string(out), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			fields[k] = v
		}
	}
	job, known := fields["Job"]
	group, present := fields["ControlGroup"]
	unknown := fmt.Errorf("cannot confirm state of %s", name)
	if fields["Id"] != name || fields["LoadState"] != "loaded" || !known || job != "" || !present {
		return "", unknown
	}
	switch fields["ActiveState"] + "/" + fields["SubState"] {
	case "active/running":
		if id := fields["InvocationID"]; id != "" {
			return id, nil
		}
	case "inactive/dead", "failed/failed":
		if group == "" {
			return "", nil
		}
		if !filepath.IsAbs(group) || filepath.Clean(group) != group {
			return "", unknown
		}
		dir := filepath.Join(root, group)
		events, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
		if err == nil && bytes.Contains(append([]byte{'\n'}, events...), []byte("\npopulated 0\n")) {
			return "", nil
		}
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			_, err = os.Stat(filepath.Join(root, "cgroup.controllers"))
			return "", err
		}
	}
	return "", unknown
}
