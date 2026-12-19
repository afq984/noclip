package launch

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// unshare is util-linux's unshare(1).
const unshare = "/usr/bin/unshare"

// Private takes the namespace step: it re-executes the launcher's own
// program through unshare(1) as `inner N args...`, in a user and mount
// namespace of its own with every mount private, and returns only on
// failure. N is a descriptor for the mount namespace the launcher started
// in, which the inner stage hands to Entered before it reads its settings.
// The inner stage ends in Exec, which checks that every mount is private.
// The step comes before the launcher reads its settings or opens anything to
// mount, so mounts the host makes later never reach the box.
//
// Private takes the step every time it is called: nothing inherited, such
// as an environment variable, can skip it. unshare runs without --fork, so
// the launcher keeps its process: under the box's unit, the main process
// still ends as bubblewrap.
func Private(inner string, args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Not close-on-exec: it passes through unshare.
	ns, err := unix.Open("/proc/self/ns/mnt", unix.O_RDONLY, 0)
	if err != nil {
		return err
	}
	argv := slices.Concat(stage(), []string{exe, inner, strconv.Itoa(ns)}, args)
	err = unix.Exec(argv[0], argv, os.Environ())
	unix.Close(ns)
	return fmt.Errorf("the namespace step: %s: %w", argv[0], err)
}

// nsGetNSType is NS_GET_NSTYPE, _IO(0xb7, 0x3) in ioctl_ns(2).
const nsGetNSType = 0xb703

// Entered is the inner stage's first step, given the stage's arguments. It
// refuses to go on unless the first names a descriptor, as Private passes
// it, for a mount namespace other than the one the launcher is in now; it
// closes the descriptor and returns the other arguments. The inner stage run
// by hand, without the step, stops here: on a host whose mounts are already
// private, Exec's check alone would let it share the host's mounts. A caller
// who forges the descriptor controls the launcher anyway.
func Entered(args []string) ([]string, error) {
	refused := errors.New("the launcher's inner stage runs only after its namespace step: use noclip box start")
	if len(args) == 0 {
		return nil, refused
	}
	fd, err := strconv.Atoi(args[0])
	if err != nil || fd <= 2 {
		return nil, refused
	}
	defer unix.Close(fd)
	if kind, err := unix.IoctlRetInt(fd, nsGetNSType); err != nil || kind != unix.CLONE_NEWNS {
		return nil, fmt.Errorf("descriptor %d is not a mount namespace: %w", fd, refused)
	}
	var before, now unix.Stat_t
	if err := unix.Fstat(fd, &before); err != nil {
		return nil, err
	}
	if err := unix.Stat("/proc/self/ns/mnt", &now); err != nil {
		return nil, err
	}
	if before.Dev == now.Dev && before.Ino == now.Ino {
		return nil, fmt.Errorf("the mount namespace didn't change: %w", refused)
	}
	return args[1:], nil
}

// stage is the namespace step's command, which ends where the launcher's own
// command follows: a new user namespace mapping the user to itself, and a new
// mount namespace with / made recursively private. A network namespace for
// the box joins here.
func stage() []string {
	return []string{unshare, "--user", "--map-current-user", "--mount", "--propagation", "private", "--"}
}

// privateMounts refuses a mount namespace where any mount still receives
// mounts from elsewhere: shared with a peer group, or a slave of one
// (mountinfo's optional fields, proc_pid_mountinfo(5)). It can't tell a
// namespace of the launcher's own from the host's when the host's mounts
// are private too; Entered does.
func privateMounts() error {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		f := strings.Split(line, " ")
		sep := slices.Index(f, "-")
		if len(f) < 7 || sep < 6 {
			return fmt.Errorf("mountinfo line %q", line)
		}
		for _, tag := range f[6:sep] {
			if strings.HasPrefix(tag, "shared:") || strings.HasPrefix(tag, "master:") {
				return fmt.Errorf("mount %s receives mounts from the host (%s): the launcher must run in a private mount namespace", f[4], tag)
			}
		}
	}
	return nil
}
