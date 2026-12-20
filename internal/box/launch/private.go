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

// Private takes the private step: it re-executes the launcher's own program
// through unshare(1) as `inner M N args...`, in a user and mount namespace of
// its own with every mount private, mapping the user's IDs, uid and gid, to
// themselves, and returns only on failure. M and N are descriptors for the
// mount and network namespaces the step started in, which the inner stage
// hands to Entered before it reads its settings. The inner stage ends in
// Exec, which checks that every mount is private. The step comes before the
// launcher reads its settings or opens anything to mount, so mounts the host
// makes later never reach the box.
//
// Private takes the step every time it is called: nothing inherited, such
// as an environment variable, can skip it. unshare runs without --fork, so
// the launcher keeps its process.
func Private(uid, gid int, inner string, args ...string) error {
	return private(uid, gid, inner, args, false)
}

// private is Private; for a test, skip execs the inner stage without the
// step, as a launcher that left the step out would.
func private(uid, gid int, inner string, args []string, skip bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Descriptor 3 stays taken into the inner stage. Its Go runtime, given a
	// nonblocking standard descriptor, makes its poller during its start, on
	// the lowest free descriptor, before Entered can hold 3, and the box's
	// listener goes there later. Whatever this stage holds on 3, such as its
	// own poller or cgroup file, stays open across the exec, inert there; if
	// 3 is free, the mount namespace's descriptor takes it below.
	if _, err := unix.FcntlInt(3, unix.F_SETFD, 0); err != nil && err != unix.EBADF {
		return err
	}
	// Not close-on-exec: they pass through unshare.
	var fds []string
	for _, ns := range []string{"/proc/self/ns/mnt", "/proc/self/ns/net"} {
		fd, err := unix.Open(ns, unix.O_RDONLY, 0)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		fds = append(fds, strconv.Itoa(fd))
	}
	argv := slices.Concat(stage(uid, gid), []string{exe, inner}, fds, args)
	if skip {
		argv = argv[len(stage(uid, gid)):]
	}
	err = unix.Exec(argv[0], argv, os.Environ())
	return fmt.Errorf("the namespace step: %s: %w", argv[0], err)
}

// nsGetNSType is NS_GET_NSTYPE, _IO(0xb7, 0x3) in ioctl_ns(2).
const nsGetNSType = 0xb703

// Entered is the inner stage's first step, given the stage's arguments. It
// refuses to go on unless the first two name descriptors, as Private passes
// them: one for a mount namespace other than the one the launcher is in now,
// and one for the very network namespace it is in, which under the network
// stage holds the box's rules. It closes both and returns the other
// arguments. The inner stage run by hand, without the step, stops here: on a
// host whose mounts are already private, Exec's check alone would let it
// share the host's mounts. A caller who forges the descriptors controls the
// launcher anyway.
//
// Once the two descriptors close, Entered puts /dev/null on descriptor 3 if 3
// is free, before the stage opens anything; the checks open nothing. Exec puts
// the box's listener on 3, and a descriptor the Go runtime opens later, such
// as its poller's when the stage reads its settings, would otherwise land on 3
// and be replaced with the runtime still using it. Descriptor 3 is free here
// when the private step passed the mount namespace's descriptor on 3, or when
// the stage runs by hand with 3 free. Private keeps 3 taken when the stage
// starts, since the runtime's own start can open its poller: run by hand with
// 3 free and a nonblocking standard descriptor, the stage fails as before.
func Entered(args []string) ([]string, error) {
	rest, err := entered(args)
	if err != nil {
		return nil, err
	}
	return rest, reserve()
}

// reserve puts /dev/null on descriptor 3 if 3 is free.
func reserve() error {
	if _, err := unix.FcntlInt(3, unix.F_GETFD, 0); err != unix.EBADF {
		return nil
	}
	null, err := unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil || null == 3 {
		return err
	}
	// The open lands on 3 when 0 to 2 are open, as the Go runtime keeps
	// them from its start; this covers anything else.
	err = unix.Dup3(null, 3, unix.O_CLOEXEC)
	unix.Close(null)
	return err
}

func entered(args []string) ([]string, error) {
	refused := errors.New("the launcher's inner stage runs only after its namespace step: use noclip box start")
	if len(args) < 2 {
		return nil, refused
	}
	var fds [2]int
	for i := range fds {
		fd, err := strconv.Atoi(args[i])
		if err != nil || fd <= 2 || slices.Contains(fds[:i], fd) {
			return nil, refused
		}
		fds[i] = fd
		defer unix.Close(fd)
	}
	for i, ns := range []struct {
		kind int
		path string
		same bool // the namespace must be the descriptor's, rather than another
	}{{unix.CLONE_NEWNS, "/proc/self/ns/mnt", false}, {unix.CLONE_NEWNET, "/proc/self/ns/net", true}} {
		if kind, err := unix.IoctlRetInt(fds[i], nsGetNSType); err != nil || kind != ns.kind {
			return nil, fmt.Errorf("descriptor %d is not the namespace %s: %w", fds[i], ns.path, refused)
		}
		var given, now unix.Stat_t
		if err := unix.Fstat(fds[i], &given); err != nil {
			return nil, err
		}
		if err := unix.Stat(ns.path, &now); err != nil {
			return nil, err
		}
		if same := given.Dev == now.Dev && given.Ino == now.Ino; same != ns.same {
			return nil, fmt.Errorf("%s isn't the namespace the step left it in: %w", ns.path, refused)
		}
	}
	return args[2:], nil
}

// stage is the private step's command, which ends where the launcher's own
// command follows: a new user namespace mapping the user's IDs to
// themselves, whatever the caller's IDs are in its own (under pasta, 0), and
// a new mount namespace with / made recursively private.
func stage(uid, gid int) []string {
	return []string{unshare, "--user", "--map-user=" + strconv.Itoa(uid), "--map-group=" + strconv.Itoa(gid),
		"--mount", "--propagation", "private", "--"}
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
