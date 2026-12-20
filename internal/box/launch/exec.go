package launch

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// SocketPath is the box's listening socket on the host.
func SocketPath(runtime, id string) string {
	return filepath.Join(runtime, "noclip", "boxes", id, "box.sock")
}

// socketPath checks the box's socket path, which a socket address must hold,
// before anything is created.
func socketPath(runtime, id string) (string, error) {
	if !ValidID(id) {
		return "", fmt.Errorf("invalid box ID %q", id)
	}
	if err := cleanAbs("runtime folder", runtime); err != nil {
		return "", err
	}
	path := SocketPath(runtime, id)
	if len(path) >= len(unix.RawSockaddrUnix{}.Path) {
		return "", fmt.Errorf("socket path %s is too long", path)
	}
	return path, nil
}

// Listen creates the box's runtime folder (0700) and its listening socket
// box.sock (0600), and returns the socket's descriptor, which closes on exec.
// A lock in the folder serializes launchers for one box through listen. It
// replaces a socket nothing listens on, and refuses one that answers or whose
// state it can't tell.
func Listen(runtime, id string) (int, error) {
	path, err := socketPath(runtime, id)
	if err != nil {
		return -1, err
	}
	dir := runtime
	for _, name := range []string{"noclip", "boxes", id} {
		dir = filepath.Join(dir, name)
		if err := unix.Mkdir(dir, 0700); err != nil && err != unix.EEXIST {
			return -1, fmt.Errorf("%s: %w", dir, err)
		}
		var st unix.Stat_t
		if err := unix.Lstat(dir, &st); err != nil {
			return -1, fmt.Errorf("%s: %w", dir, err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return -1, fmt.Errorf("%s must be a folder, not a link", dir)
		}
	}
	if err := unix.Chmod(dir, 0700); err != nil {
		return -1, err
	}
	lock, err := unix.Open(filepath.Join(dir, "lock"), unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return -1, err
	}
	defer unix.Close(lock)
	if err := unix.Flock(lock, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return -1, fmt.Errorf("box %s is being started: %w", id, err)
	}
	addr := &unix.SockaddrUnix{Name: path}
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err == nil {
		if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
			return -1, fmt.Errorf("%s is not a socket", path)
		}
		// Non-blocking, so a full backlog answers at once.
		probe, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
		if err != nil {
			return -1, err
		}
		err = unix.Connect(probe, addr)
		unix.Close(probe)
		switch err {
		case nil, unix.EAGAIN:
			return -1, fmt.Errorf("box %s is already running", id)
		case unix.ECONNREFUSED:
			if err := unix.Unlink(path); err != nil {
				return -1, err
			}
		default:
			return -1, fmt.Errorf("can't tell whether box %s is running: %w", id, err)
		}
	} else if err != unix.ENOENT {
		return -1, err
	}
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	old := unix.Umask(0177)
	err = unix.Bind(fd, addr)
	unix.Umask(old)
	if err == nil {
		err = unix.Listen(fd, 64)
	}
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// journald is where systemd connects a unit's journal streams.
const journald = "/run/systemd/journal/stdout"

// outputs keeps standard output and error, each on its own, only where it is
// the journal stream: its device and inode match $JOURNAL_STREAM
// ("device:inode"), it is a Unix stream socket, and its peer is peer, journald's
// stream socket. Anything else becomes null. Every process in the box can
// reopen bubblewrap's descriptors through /proc, so nothing else may reach
// the box this way: not a host file, folder, pipe, terminal, or a socket to
// another service, such as an agent's.
func outputs(null int, journal, peer string) error {
	dev, ino, ok := strings.Cut(journal, ":")
	for _, fd := range []int{1, 2} {
		var st unix.Stat_t
		if ok && unix.Fstat(fd, &st) == nil && strconv.FormatUint(st.Dev, 10) == dev && strconv.FormatUint(st.Ino, 10) == ino &&
			st.Mode&unix.S_IFMT == unix.S_IFSOCK && journalPeer(fd, peer) {
			continue
		}
		if err := unix.Dup3(null, fd, 0); err != nil {
			return err
		}
	}
	return nil
}

func journalPeer(fd int, peer string) bool {
	domain, err1 := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_DOMAIN)
	kind, err2 := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
	sa, err3 := unix.Getpeername(fd)
	addr, isUnix := sa.(*unix.SockaddrUnix)
	return err1 == nil && err2 == nil && err3 == nil && domain == unix.AF_UNIX && kind == unix.SOCK_STREAM &&
		isUnix && addr.Name == peer
}

// place moves fd to target without close-on-exec, replacing whatever is
// there: a descriptor inherited by mistake, or one the Go runtime keeps, such
// as its cgroup CPU limit file (Go 1.27 holds it on the lowest free
// descriptor and rereads it every second, ignoring read errors). The runtime
// may still use the number in the moment before exec; on the socket or
// /dev/null its reads fail, and anything worse ends the launcher before the
// box starts.
func place(fd, target int) error {
	if fd == target {
		_, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0)
		return err
	}
	return unix.Dup3(fd, target, 0)
}

// Exec starts the box: it replaces the calling process with bubblewrap. It
// belongs to the launcher's inner stage, after Private's step, and first
// refuses a mount namespace whose mounts aren't all private, so that every
// object it opens and checks is in the namespace bubblewrap mounts from. The
// box process gets /dev/null as input, the journal or /dev/null as output
// and error, and the listening socket as descriptor 3. Only the descriptors
// of the checked objects pass above it, and bubblewrap closes each once it
// has mounted it. Exec returns only on failure, with the caller's output and
// error back in place to report it.
func Exec(c Config) error { return run(c, options{peer: journald}) }

// options vary Exec for tests.
type options struct {
	peer    string // journald's stream socket
	checked func() // runs between the checks and exec
	shared  bool   // skips the private namespace check: only the positive control
}

func run(c Config, o options) (err error) {
	if !o.shared {
		if err := privateMounts(); err != nil {
			return err
		}
	}
	if _, err := socketPath(c.Runtime, c.ID); err != nil {
		return err
	}
	// An open takes the lowest free descriptor: one that lands on 0, 1 or 2
	// fills a standard descriptor the caller left closed, so nothing opened
	// below takes its number. The Go runtime does the same at startup.
	null, err := unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
	for err == nil && null <= 2 {
		null, err = unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
	}
	if err != nil {
		return err
	}
	// Descriptor 0 becomes /dev/null, the null source for everything below.
	// Descriptor 3 holds /dev/null too until the listener takes it, so no
	// object opened below lands there; the descriptor opened above may itself
	// be 3, the lowest free one. Nothing the Go runtime opened before run may
	// be on 3 either: Private keeps 3 taken as the inner stage starts, and
	// Entered holds it once its checks close their descriptors, so the
	// runtime's poller lands elsewhere.
	for _, fd := range []int{0, 3} {
		if err := place(null, fd); err != nil {
			return err
		}
	}
	if null != 3 {
		unix.Close(null)
	}
	args, fds, err := Prepare(c)
	if err != nil {
		return err
	}
	defer func() {
		for _, fd := range fds {
			unix.Close(fd)
		}
	}()
	if o.checked != nil {
		o.checked()
	}
	unix.Umask(0077)
	listener, err := Listen(c.Runtime, c.ID)
	if err != nil {
		return err
	}
	// A failed launch stops listening, so a retry can start the box.
	defer unix.Close(listener)
	if err := place(listener, 3); err != nil {
		return err
	}
	defer unix.Close(3)
	// Keep the caller's output and error, so that a failure after they are
	// replaced is still reported where the caller looks.
	saved, err := saveOutputs()
	if err != nil {
		return err
	}
	defer func() { err = restoreOutputs(saved, err) }()
	if err := outputs(0, os.Getenv("JOURNAL_STREAM"), o.peer); err != nil {
		return err
	}
	if err := unix.CloseRange(4, math.MaxUint32, unix.CLOSE_RANGE_CLOEXEC); err != nil {
		return err
	}
	for _, fd := range fds {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0); err != nil {
			return err
		}
	}
	// The parent-death signal the network stage armed lives on the thread
	// that exec'd this stage; an exec keeps only its own thread's. So it is
	// armed again on the thread that execs bubblewrap, which arms its own.
	runtime.LockOSThread()
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0); err != nil {
		return err
	}
	return unix.Exec(c.Bwrap, args, []string{})
}

// saveOutputs copies standard output and error, close-on-exec, above
// descriptor 3. If either copy fails, it closes the other and reports why.
func saveOutputs() ([]int, error) {
	var saved []int
	for _, fd := range []int{1, 2} {
		c, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 4)
		if err != nil {
			// Close the copy made so far.
			return nil, errors.Join(fmt.Errorf("can't keep descriptor %d to report errors on: %w", fd, err), restoreOutputs(saved, nil))
		}
		saved = append(saved, c)
	}
	return saved, nil
}

// restoreOutputs puts the saved copies back as standard output and error if
// err is set, and closes them. A failure to put one back joins err.
func restoreOutputs(saved []int, err error) error {
	for i, c := range saved {
		if err != nil {
			if e := unix.Dup3(c, i+1, 0); e != nil {
				err = errors.Join(err, fmt.Errorf("can't put back descriptor %d: %w", i+1, e))
			}
		}
		unix.Close(c)
	}
	return err
}
