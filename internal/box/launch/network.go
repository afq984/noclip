package launch

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/afq984/noclip/internal/box/netrules"
	"golang.org/x/sys/unix"
)

// The network's programs.
const (
	pasta = "/usr/bin/pasta"
	nft   = "/usr/bin/nft"
)

// netOptions vary the network stages for tests.
type netOptions struct {
	pasta, nft  string                         // the programs, if not the usual ones
	pastaArgs   []string                       // more flags for pasta
	rules       string                         // appended to the ruleset
	prefixes    func() ([]netip.Prefix, error) // reads the host's prefixes, if not HostPrefixes
	skipPrivate bool                           // the network stage execs the inner stage without the private step
}

func (o netOptions) withDefaults() netOptions {
	if o.pasta == "" {
		o.pasta = pasta
	}
	if o.nft == "" {
		o.nft = nft
	}
	if o.prefixes == nil {
		o.prefixes = netrules.HostPrefixes
	}
	return o
}

// Start is the launcher's outer stage, in the host's namespaces. It reads
// every address the host has, then replaces the process with pasta, which
// makes the box's user and network namespaces and runs the network stage,
// netStage, in them, as `netStage PID UID GID NETNS PREFIXES inner...`: the
// outer stage's process ID, which pasta keeps, the user's IDs, the identity
// of the host's network namespace, and the host's prefixes. pasta answers
// the box's DNS at netrules.Forwarder and sends it to resolver: the host's
// resolver if resolver is zero, else that address, which must be IPv4, as
// the forwarder is (an IPv4-mapped address counts), and one the box's own
// rules don't refuse. Start refuses a host resolver file that the box's DNS
// doesn't support (resolverLayout), or that isn't a regular file. With the
// host's resolver, if that file confirms no IPv4 nameserver, Start says on
// its error output that the box's DNS may be unavailable, and goes on. Start returns only
// on failure.
//
// Start takes the step every time it is called: nothing inherited skips it.
// pasta stays in the foreground as this process, so under the box's unit the
// main process ends as pasta, with bubblewrap below it.
func Start(netStage string, resolver netip.Addr, inner ...string) error {
	return start(netStage, resolver, inner, netOptions{})
}

func start(netStage string, resolver netip.Addr, inner []string, o netOptions) error {
	o = o.withDefaults()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	missing, err := CheckResolver()
	if err != nil {
		return err
	}
	// The host's addresses can be read only here: pasta's namespace has
	// copies of some of them, and none of the others.
	host, err := o.prefixes()
	if err != nil {
		return err
	}
	if resolver.IsValid() {
		// The forwarder is IPv4, and pasta pairs it with a target of the
		// same version.
		if resolver = resolver.Unmap(); !resolver.Is4() {
			return fmt.Errorf("the resolver %v isn't an IPv4 address, as the box's forwarder is", resolver)
		}
		if netrules.Refused(resolver, host) {
			return fmt.Errorf("the resolver %v is an address the box's rules refuse", resolver)
		}
	} else if missing != "" {
		// The box starts, and its journal says why it may not resolve names.
		fmt.Fprintln(os.Stderr, "noclip box: could not confirm an IPv4 nameserver for the box's forwarder; DNS may be unavailable:", missing)
	}
	ns, err := nsID("/proc/self/ns/net")
	if err != nil {
		return err
	}
	ps := make([]string, len(host))
	for i, p := range host {
		ps[i] = p.String()
	}
	dns := []string{"--dns-forward", netrules.Forwarder.String()}
	if resolver.IsValid() {
		dns = append(dns, "--dns-host", resolver.String())
	}
	argv := slices.Concat([]string{o.pasta, "--foreground", "--quiet", "--no-pidns", "--config-net",
		"--tcp-ports", "none", "--udp-ports", "none", "--tcp-ns", "none", "--udp-ns", "none",
		"--no-map-gw", "--map-host-loopback", "none", "--map-guest-addr", "none"}, dns, o.pastaArgs,
		[]string{"--", exe, netStage, strconv.Itoa(os.Getpid()), strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getgid()),
			ns, strings.Join(ps, ",")}, inner)
	err = unix.Exec(argv[0], argv, os.Environ())
	return fmt.Errorf("the network step: %s: %w", argv[0], err)
}

// CheckResolver returns an error if the host's /etc/resolv.conf prevents
// a box from starting. Otherwise missing says why the file may give pasta
// no IPv4 nameserver. Prepare checks the layout again at mount time.
func CheckResolver() (missing string, err error) {
	if _, err := resolverLayout(); err != nil {
		return "", err
	}
	return hostResolver(resolvConf)
}

// maxResolvConf bounds what the outer stage reads of the host's resolver
// file.
const maxResolvConf = 64 << 10

// hostResolver says why pasta may have no IPv4 target for the box's
// forwarder in the host's resolver file at path, or "" if the file confirms
// one: a line that is "nameserver", one space and an IPv4 address alone.
// pasta sends the forwarder's queries to the first IPv4 nameserver it takes,
// even after IPv6 ones, and with none it answers nothing, warning only when
// it takes no nameserver at all. pasta takes no line with a tab, leading or
// trailing space, or a comment; it does take more spaces before the
// address, which this check doesn't confirm, and so warns needlessly.
//
// The file is opened without waiting and must be a regular file, or the
// read, here or in pasta, could wait forever, as on a FIFO with no writer.
// A file that isn't there, such as resolved's stub file while resolved is
// stopped, gives pasta no nameserver either, and only warns; any other
// failure to open it, such as a FIFO no one may open or a socket, refuses.
func hostResolver(path string) (missing string, err error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		return (&fs.PathError{Op: "open", Path: path, Err: err}).Error(), nil
	}
	if err != nil {
		return "", fmt.Errorf("%w: pasta and the box's DNS need a regular file they can read", &fs.PathError{Op: "open", Path: path, Err: err})
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return "", &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return "", fmt.Errorf("%s leads to something other than a regular file, which pasta and the box's DNS need", path)
	}
	b := make([]byte, maxResolvConf)
	n := 0
	for n < len(b) {
		m, err := unix.Read(fd, b[n:])
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return "", &fs.PathError{Op: "read", Path: path, Err: err}
		}
		if m == 0 {
			break
		}
		n += m
	}
	lines := strings.Split(string(b[:n]), "\n")
	if n == len(b) {
		// The last line may be cut short.
		lines = lines[:len(lines)-1]
	}
	for _, line := range lines {
		if addr, ok := strings.CutPrefix(line, "nameserver "); ok {
			if a, err := netip.ParseAddr(addr); err == nil && a.Is4() {
				return "", nil
			}
		}
	}
	return fmt.Sprintf(`%s has no line of "nameserver", one space and an IPv4 address`, path), nil
}

// nsID names a namespace by its device and inode.
func nsID(path string) (string, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino), nil
}

// Network is the network stage, which pasta runs as root in the box's new
// user namespace, with every capability there, given Start's arguments. In
// order, it arms its parent-death signal; checks that its parent is pasta,
// that its user and group maps are pasta's, mapping only the user to 0, and
// that its network namespace isn't the host's; loads the box's rules with
// nft, whole; and takes the private step into the inner stage, passing it a
// descriptor for the network namespace that holds the rules. Network returns
// only on failure. Nothing in the box can change the rules: every box process
// sits below the private step's user namespace, without a capability in
// pasta's.
func Network(args []string) error { return network(args, netOptions{}) }

func network(args []string, o netOptions) error {
	o = o.withDefaults()
	// The kernel keeps a parent-death signal per thread, and an exec keeps
	// only its own thread's: the signal and the exec below share this one.
	runtime.LockOSThread()
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0); err != nil {
		return fmt.Errorf("the network stage: %w", err)
	}
	refused := errors.New("the network stage runs only under pasta: use noclip box start")
	if len(args) < 6 {
		return refused
	}
	var ids [3]int
	for i := range ids {
		n, err := strconv.Atoi(args[i])
		if err != nil || n < 0 {
			return refused
		}
		ids[i] = n
	}
	parent, uid, gid := ids[0], ids[1], ids[2]
	// Checked once the signal is armed, so pasta can't end unnoticed between.
	if p := unix.Getppid(); p != parent {
		return fmt.Errorf("the network stage's parent is %d, not pasta's %d: %w", p, parent, refused)
	}
	for _, m := range []struct {
		file string
		id   int
	}{{"/proc/self/uid_map", uid}, {"/proc/self/gid_map", gid}} {
		b, err := os.ReadFile(m.file)
		if got, want := strings.Join(strings.Fields(string(b)), " "), fmt.Sprintf("0 %d 1", m.id); err != nil || got != want {
			return fmt.Errorf("%s is %q, not pasta's %q: %w", m.file, got, want, refused)
		}
	}
	if ns, err := nsID("/proc/self/ns/net"); err != nil || ns == args[3] {
		return fmt.Errorf("the network namespace is the host's: %w", refused)
	}
	var host []netip.Prefix
	for _, s := range strings.Split(args[4], ",") {
		if s == "" {
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return fmt.Errorf("the host's prefix %q: %w", s, err)
		}
		host = append(host, p)
	}
	rules, err := netrules.Ruleset(host)
	if err != nil {
		return err
	}
	if err := load(o.nft, rules+o.rules); err != nil {
		return fmt.Errorf("the box's network rules: %w", err)
	}
	return private(uid, gid, args[5], args[6:], o.skipPrivate)
}

// load gives nft the rules on its input, and succeeds only if nft read every
// byte of them and exited 0: nft applies its input as one transaction. nft
// dies with the stage, which is its parent.
func load(path, rules string) error {
	cmd := exec.Command(path, "-f", "-")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	n, werr := io.WriteString(in, rules)
	cerr := in.Close()
	err = cmd.Wait()
	switch {
	case werr != nil || n != len(rules):
		return fmt.Errorf("wrote %d of %d bytes: %v", n, len(rules), werr)
	case cerr != nil:
		return cerr
	}
	return err
}
