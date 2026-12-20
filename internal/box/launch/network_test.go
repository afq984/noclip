package launch

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/netrules"
	"golang.org/x/sys/unix"
)

// The host's resolver file confirms an IPv4 target for pasta's forwarder only
// with a line pasta surely takes: "nameserver", one space and an IPv4
// address, even after an IPv6 one; not a tab, the spacings pasta refuses, or
// a line past the read's limit. A FIFO with no writer is refused at once.
func TestHostResolver(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "resolv.conf")
	for text, ok := range map[string]bool{
		"nameserver 127.0.0.53\n":                                       true,
		"nameserver 2a00:9::53\nnameserver 127.0.0.53\n":                true,
		"nameserver 2a00:9::53\nnameserver\t127.0.0.53\n":               false,
		"nameserver 127.0.0.53 \n":                                      false,
		"  nameserver 127.0.0.53\n":                                     false,
		"nameserver 127.0.0.53 # resolved\n":                            false,
		"options edns0\nnameserver 2a00:1::1\n":                         false,
		"# nameserver 10.0.0.1\nnameserver fe80::1%eth0\n":              false,
		"nameserver\nsearch lan\n":                                      false,
		"":                                                              false,
		strings.Repeat("# padding\n", 7000) + "nameserver 127.0.0.53\n": false,
	} {
		os.WriteFile(path, []byte(text), 0600)
		if missing, err := hostResolver(path); err != nil || (missing == "") != ok {
			t.Errorf("hostResolver(%.40q) = %q, %v", text, missing, err)
		}
	}
	if missing, err := hostResolver(path + ".missing"); err != nil || missing == "" {
		t.Errorf("hostResolver with no file = %q, %v", missing, err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := hostResolver(fifo)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Errorf("hostResolver on a FIFO = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hostResolver waited on a FIFO with no writer")
	}
}

// resolvMain stands in for the host's resolver files, as launch-resolv
// LAYOUT ARGV..., in a mount namespace of its own: tmpfs over /etc and /run,
// resolved's folder holding its stub file, its uplink file resolv.conf, and
// another folder; and /etc/resolv.conf a link, as LAYOUT names. In the fifo
// and socket layouts, the stub file is a FIFO no one may open, or a bound
// socket. Then it runs ARGV.
func resolvMain(layout string, argv []string) {
	dir := "/run/systemd/resolve"
	err := unix.Mount("etc", "/etc", "tmpfs", 0, "mode=0755")
	if err == nil {
		err = unix.Mount("run", "/run", "tmpfs", 0, "mode=0755")
	}
	if err == nil {
		err = os.MkdirAll(dir+"/extra", 0755)
	}
	if err == nil {
		err = os.WriteFile(dir+"/resolv.conf", []byte("nameserver 127.0.0.53\n"), 0644)
	}
	if err == nil {
		switch layout {
		case "fifo":
			err = unix.Mkfifo(dir+"/stub-resolv.conf", 0)
		case "socket":
			var fd int
			if fd, err = unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0); err == nil {
				err = unix.Bind(fd, &unix.SockaddrUnix{Name: dir + "/stub-resolv.conf"})
			}
		default:
			err = os.WriteFile(dir+"/stub-resolv.conf", []byte("nameserver 127.0.0.53\n"), 0644)
		}
	}
	if err == nil {
		err = os.Symlink(map[string]string{
			"stub": "../run/systemd/resolve/stub-resolv.conf", "stub-absolute": dir + "/stub-resolv.conf",
			"uplink": "../run/systemd/resolve/resolv.conf", "uplink-absolute": dir + "/resolv.conf",
			"extra": "../run/systemd/resolve/extra/../stub-resolv.conf",
			"fifo":  "../run/systemd/resolve/stub-resolv.conf", "socket": "../run/systemd/resolve/stub-resolv.conf",
		}[layout], "/etc/resolv.conf")
	}
	if err == nil {
		err = unix.Exec(argv[0], argv, os.Environ())
	}
	fmt.Fprintln(os.Stderr, "launch-resolv:", err)
	os.Exit(1)
}

// The outer stage execs pasta only on a host resolver layout the box's DNS
// supports, with either resolver: resolved's stub link, in both its
// spellings, to its stub file. It refuses, before pasta runs, resolved's
// uplink link in both spellings, a stub link through another folder that
// works on the host, and the exact stub link to a FIFO no one may open or to
// a socket. The outer stage runs with no capabilities, as the unit's does.
func TestStartResolverLayouts(t *testing.T) {
	for _, c := range []struct{ layout, want string }{
		{"stub", ""},
		{"stub-absolute", ""},
		{"uplink", "/etc/resolv.conf links to ../run/systemd/resolve/resolv.conf: "},
		{"uplink-absolute", "/etc/resolv.conf links to /run/systemd/resolve/resolv.conf: "},
		{"extra", "/etc/resolv.conf links to ../run/systemd/resolve/extra/../stub-resolv.conf: "},
		{"fifo", "open /etc/resolv.conf: permission denied: "},
		{"socket", "open /etc/resolv.conf: no such device or address: "},
	} {
		for _, resolver := range []string{"", "93.184.215.14"} {
			out := t.TempDir() + "/argv"
			cmd := exec.Command("/usr/bin/unshare", "--user", "--map-current-user", "--keep-caps", "--mount", "--",
				os.Args[0], "launch-resolv", c.layout, "/usr/bin/setpriv", "--inh-caps=-all", "--ambient-caps=-all", "--",
				os.Args[0], "launch-start", resolver, "launch-netinner", "start", "b1")
			cmd.Env = append(os.Environ(), "NOCLIP_TEST_START=pasta="+fakePasta(t, out))
			b, err := cmd.CombinedOutput()
			_, ran := os.Stat(out)
			switch {
			case c.want == "" && (err != nil || ran != nil):
				t.Errorf("%s, resolver %q: %v, pasta ran: %v: %s", c.layout, resolver, err, ran == nil, b)
			case c.want != "" && (err == nil || !strings.Contains(string(b), c.want) || ran == nil):
				t.Errorf("%s, resolver %q: %v, pasta ran: %v: %q, want %q", c.layout, resolver, err, ran == nil, b, c.want)
			}
		}
	}
}

// The network stages' test modes, run by TestMain:
//   - launch-start RESOLVER INNER...: the outer stage, with options from
//     $NOCLIP_TEST_START, running launch-net as the network stage;
//   - launch-net ARGS...: the network stage, with options from
//     $NOCLIP_TEST_NET;
//   - launch-netinner M N: an inner stage that reports where it runs;
//   - launch-nethooked M N JOB: an inner stage that launches JOB's box,
//     pausing between its checks and exec until a line arrives on its input;
//     if its input ends instead, it waits for good.

func startMain(resolver string, inner []string) {
	var o netOptions
	for _, opt := range strings.Fields(os.Getenv("NOCLIP_TEST_START")) {
		switch k, v, _ := strings.Cut(opt, "="); k {
		case "pasta":
			o.pasta = v
		case "prefix-error":
			o.prefixes = func() ([]netip.Prefix, error) { return nil, errors.New("the dump was cut short") }
		}
	}
	r, _ := netip.ParseAddr(resolver)
	fmt.Fprintln(os.Stderr, "launch:", start("launch-net", r, inner, o))
	os.Exit(1)
}

func netMain(args []string) {
	var o netOptions
	for _, opt := range strings.Fields(os.Getenv("NOCLIP_TEST_NET")) {
		switch k, v, _ := strings.Cut(opt, "="); k {
		case "bad-rules":
			o.rules = "table inet broken { chain c { type filter hook output priority 0; ip daddr 1.2.3.4/33 accept; } }\n"
		case "no-nft":
			o.nft = "/nonexistent/nft"
		case "nft":
			o.nft = v
		case "skip-private":
			o.skipPrivate = true
		}
	}
	fmt.Fprintln(os.Stderr, "launch:", network(args, o))
	os.Exit(1)
}

// innerReport is where launch-netinner ran, and what its probes met.
type innerReport struct {
	UID, GID int
	CapEff   string
	MntGiven string            // the mount namespace the private step started in, from its descriptor
	MntOwn   string            // the inner stage's own
	Probes   map[string]string // by address: "sent", or the error's name
}

func netInnerMain(args []string) {
	var r innerReport
	if len(args) > 0 {
		var st unix.Stat_t
		if fd, err := strconv.Atoi(args[0]); err == nil && unix.Fstat(fd, &st) == nil {
			r.MntGiven = fmt.Sprintf("%d:%d", st.Dev, st.Ino)
		}
	}
	r.MntOwn, _ = nsID("/proc/self/ns/mnt")
	if _, err := Entered(args); err != nil {
		fmt.Fprintln(os.Stderr, "launch:", err)
		os.Exit(1)
	}
	r.UID, r.GID, r.Probes = os.Getuid(), os.Getgid(), map[string]string{}
	status, _ := os.ReadFile("/proc/self/status")
	for l := range strings.Lines(string(status)) {
		if v, ok := strings.CutPrefix(l, "CapEff:"); ok {
			r.CapEff = strings.TrimSpace(v)
		}
	}
	for _, s := range strings.Fields(os.Getenv("NOCLIP_TEST_PROBES")) {
		r.Probes[s] = sendUDP(netip.MustParseAddrPort(s))
	}
	b, _ := json.Marshal(r)
	fmt.Printf("entered %s\n", b)
	os.Exit(0)
}

// sendUDP sends a datagram and says "sent", or names the error.
func sendUDP(ap netip.AddrPort) string {
	family, sa := unix.AF_INET, unix.Sockaddr(nil)
	if ap.Addr().Is4() {
		sa = &unix.SockaddrInet4{Port: int(ap.Port()), Addr: ap.Addr().As4()}
	} else {
		family, sa = unix.AF_INET6, &unix.SockaddrInet6{Port: int(ap.Port()), Addr: ap.Addr().As16()}
	}
	fd, err := unix.Socket(family, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err == nil {
		err = unix.Sendto(fd, []byte("x"), 0, sa)
		unix.Close(fd)
	}
	var errno syscall.Errno
	switch {
	case err == nil:
		return "sent"
	case errors.As(err, &errno):
		return unix.ErrnoName(errno)
	}
	return err.Error()
}

func netHookedMain(args []string) {
	rest, err := Entered(args)
	var c Config
	if err == nil && len(rest) == 1 {
		err = json.Unmarshal([]byte(rest[0]), &c)
	}
	// run puts null on descriptor 0 before its checks, so the hook reads a
	// copy of the input, out of the way of the descriptors run places.
	var fd int
	if err == nil {
		fd, err = unix.FcntlInt(0, unix.F_DUPFD_CLOEXEC, 10)
	}
	if err == nil {
		in := bufio.NewReader(os.NewFile(uintptr(fd), "input"))
		err = run(c, options{checked: func() {
			fmt.Printf("checked %d\n", os.Getpid())
			if _, err := in.ReadString('\n'); err != nil {
				// The test has gone, or killed pasta: only the parent-death
				// signal ends this stage now.
				time.Sleep(time.Hour)
				os.Exit(1)
			}
		}})
	}
	fmt.Fprintln(os.Stderr, "launch:", err)
	os.Exit(1)
}

// fakePasta writes a script that records its arguments in out, one to a
// line, as pasta's stand-in.
func fakePasta(t *testing.T, out string) string {
	t.Helper()
	path := t.TempDir() + "/pasta"
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + out + "'\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

// The outer stage reads the host's addresses and execs pasta with every
// port forwarding off, no mapping to the host, its own PID namespace off,
// and the forwarder at netrules.Forwarder: the host's resolver behind it
// unless the launcher names one, given as IPv4 even when it is named mapped. It hands the network stage its process ID,
// which pasta keeps, the user's IDs, the host's network namespace and the
// host's prefixes, then the inner stage's arguments.
func TestStartArgs(t *testing.T) {
	host, err := netrules.HostPrefixes()
	if err != nil {
		t.Fatal(err)
	}
	var ps []string
	for _, p := range host {
		ps = append(ps, p.String())
	}
	hostNS, err := nsID("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	for _, c := range []struct {
		resolver string
		dns      []string
	}{
		{"", []string{"--dns-forward", "169.254.1.1"}},
		{"9.9.9.9", []string{"--dns-forward", "169.254.1.1", "--dns-host", "9.9.9.9"}},
		{"::ffff:9.9.9.9", []string{"--dns-forward", "169.254.1.1", "--dns-host", "9.9.9.9"}},
	} {
		out := t.TempDir() + "/argv"
		cmd := exec.Command(os.Args[0], "launch-start", c.resolver, "launch-netinner", "start", "b1")
		cmd.Env = append(os.Environ(), "NOCLIP_TEST_START=pasta="+fakePasta(t, out))
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("resolver %q: %v: %s", c.resolver, err, b)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		want := slices.Concat([]string{"--foreground", "--quiet", "--no-pidns", "--config-net",
			"--tcp-ports", "none", "--udp-ports", "none", "--tcp-ns", "none", "--udp-ns", "none",
			"--no-map-gw", "--map-host-loopback", "none", "--map-guest-addr", "none"}, c.dns,
			[]string{"--", exe, "launch-net", strconv.Itoa(cmd.Process.Pid), strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getgid()),
				hostNS, strings.Join(ps, ","), "launch-netinner", "start", "b1"})
		if got := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"); !slices.Equal(got, want) {
			t.Errorf("resolver %q: pasta got\n%q\nwant\n%q", c.resolver, got, want)
		}
	}
}

// The outer stage refuses, before pasta runs, a resolver the box's rules
// refuse, a resolver that isn't IPv4, as the forwarder is, and an incomplete
// read of the host's addresses; and fails when there is no pasta.
func TestStartRefuses(t *testing.T) {
	for _, c := range []struct {
		name, resolver, opt, want string
	}{
		{"a private resolver", "10.0.0.1", "", "the resolver 10.0.0.1 is an address the box's rules refuse"},
		{"an IPv6 resolver", "2606:4700:4700::1111", "", "the resolver 2606:4700:4700::1111 isn't an IPv4 address"},
		{"the host's address as resolver", "127.0.0.53", "", "the resolver 127.0.0.53 is an address the box's rules refuse"},
		{"an incomplete read", "", "prefix-error", "the dump was cut short"},
		{"no pasta", "", "pasta=/nonexistent/pasta", "the network step: /nonexistent/pasta"},
	} {
		out := t.TempDir() + "/argv"
		opt := c.opt
		if opt == "" {
			opt = "pasta=" + fakePasta(t, out)
		} else if c.opt == "prefix-error" {
			opt += " pasta=" + fakePasta(t, out)
		}
		cmd := exec.Command(os.Args[0], "launch-start", c.resolver, "launch-netinner", "start", "b1")
		cmd.Env = append(os.Environ(), "NOCLIP_TEST_START="+opt)
		b, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(b), c.want) {
			t.Errorf("%s: %v %q, want %q", c.name, err, b, c.want)
		}
		if _, err := os.Stat(out); err == nil {
			t.Errorf("%s: pasta ran", c.name)
		}
	}
}

// The network stage refuses to load rules or take the private step unless
// its parent is the one named, its maps are pasta's, mapping only the user
// to 0, and its network namespace isn't the host's; it refuses to go on if
// nft fails or is missing. Without the private step, the inner stage refuses
// on its own (Entered): its mount namespace is the network stage's. With
// everything right, the inner stage runs as the user, with no capabilities.
// Each case runs the stage as the test's child, under unshare, which keeps
// its process.
func TestNetworkStage(t *testing.T) {
	hostNS, err := nsID("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	stageWith := func(parent string, gid int, prefixes string) []string {
		return []string{os.Args[0], "launch-net", parent, strconv.Itoa(os.Getuid()), strconv.Itoa(gid), hostNS,
			prefixes, "launch-netinner"}
	}
	stage := func(parent string) []string { return stageWith(parent, os.Getgid(), "10.99.0.0/24,2a00:1::/64") }
	// A ruleset larger than a pipe holds, and an nft that closes its input
	// and exits 0 without reading it.
	var many []string
	for i := range 7000 {
		many = append(many, fmt.Sprintf("45.%d.%d.%d/32", i>>16&255, i>>8&255, i&255))
	}
	large := strings.Join(many, ",")
	closer := t.TempDir() + "/nft"
	if err := os.WriteFile(closer, []byte("#!/bin/sh\nexec 0<&-\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	self := strconv.Itoa(os.Getpid())
	root := []string{unshare, "--user", "--map-root-user", "--net", "--"}
	maps, err := os.ReadFile("/proc/self/uid_map")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		argv []string
		env  string
		want string // in the output; "entered" for the inner stage running
	}{
		{"by hand", stage(self), "", fmt.Sprintf("/proc/self/uid_map is %q, not pasta's", strings.Join(strings.Fields(string(maps)), " "))},
		{"the user mapped to itself", slices.Concat([]string{unshare, "--user", "--map-current-user", "--net", "--"}, stage(self)), "",
			fmt.Sprintf(`/proc/self/uid_map is "%d %d 1", not pasta's`, os.Getuid(), os.Getuid())},
		{"another parent", slices.Concat(root, stage("1")), "", "the network stage's parent is " + self + ", not pasta's 1"},
		{"another group", slices.Concat(root, stageWith(self, os.Getgid()+1, "10.99.0.0/24")), "",
			fmt.Sprintf(`/proc/self/gid_map is "0 %d 1", not pasta's "0 %d 1"`, os.Getgid(), os.Getgid()+1)},
		{"the host's network namespace", slices.Concat([]string{unshare, "--user", "--map-root-user", "--"}, stage(self)), "",
			"the network namespace is the host's"},
		{"rules nft refuses", slices.Concat(root, stage(self)), "bad-rules", "the box's network rules: exit status 1"},
		{"no nft", slices.Concat(root, stage(self)), "no-nft", "the box's network rules: fork/exec /nonexistent/nft"},
		{"nft that leaves a large ruleset unread", slices.Concat(root, stageWith(self, os.Getgid(), large)), "nft=" + closer,
			"the box's network rules: wrote"},
		{"a large ruleset", slices.Concat(root, stageWith(self, os.Getgid(), large)), "", "entered"},
		{"no private step", slices.Concat(root, stage(self)), "skip-private", "/proc/self/ns/mnt isn't the namespace the step left it in"},
		{"everything right", slices.Concat(root, stage(self)), "", "entered"},
	} {
		cmd := exec.Command(c.argv[0], c.argv[1:]...)
		cmd.Env = append(os.Environ(), "NOCLIP_TEST_NET="+c.env)
		b, err := cmd.CombinedOutput()
		entered := strings.Contains(string(b), "entered ")
		switch {
		case c.want == "entered" && (err != nil || !entered):
			t.Errorf("%s: %v %s", c.name, err, b)
		case c.want == "entered":
			var r innerReport
			json.Unmarshal([]byte(strings.TrimSpace(strings.SplitN(string(b), "entered ", 2)[1])), &r)
			if r.UID != os.Getuid() || r.GID != os.Getgid() || r.CapEff != "0000000000000000" {
				t.Errorf("%s: the inner stage ran as %d:%d with capabilities %s", c.name, r.UID, r.GID, r.CapEff)
			}
		case err == nil || entered || !strings.Contains(string(b), c.want):
			t.Errorf("%s: %v %q, want %q and no inner stage", c.name, err, b, c.want)
		}
	}
}

// netStandIn is a stand-in host: a user and network namespace of the test's,
// with loopback up and a public alias on it, and a LAN on d0 with a default
// route; then the launcher runs there with no capabilities, as argv.
func netStandIn(argv ...string) *exec.Cmd {
	setup := "ip link set lo up && ip addr add 45.0.0.7/32 dev lo && ip link add d0 type dummy && " +
		"ip addr add 10.77.0.1/24 dev d0 && ip link set d0 up && ip route add default via 10.77.0.254 dev d0 && " +
		`exec /usr/bin/setpriv --inh-caps=-all --ambient-caps=-all -- "$@"`
	return exec.Command(unshare, slices.Concat([]string{"--user", "--map-current-user", "--keep-caps", "--net", "--",
		"/bin/sh", "-c", setup, "sh"}, argv)...)
}

// The whole chain, in a stand-in host, with the real pasta and nft: the inner
// stage runs as the user, with no capabilities, under the box's rules, which
// refuse the host's own addresses, including the public alias on the host's
// loopback, which pasta's namespace has no copy of: the outer stage read it
// before pasta started. Both mount namespace transitions happen: pasta's
// namespace isn't the host's, and the inner stage's isn't pasta's.
func TestNetworkChain(t *testing.T) {
	cmd := netStandIn(os.Args[0], "launch-start", "", "launch-netinner")
	cmd.Env = append(os.Environ(), "NOCLIP_TEST_START=", "NOCLIP_TEST_NET=",
		"NOCLIP_TEST_PROBES=45.0.0.7:9 10.77.0.254:9 192.168.1.1:9 93.184.215.14:9 169.254.1.1:53 169.254.1.1:853")
	b, err := cmd.CombinedOutput()
	_, report, ok := strings.Cut(string(b), "entered ")
	var r innerReport
	if err != nil || !ok || json.Unmarshal([]byte(strings.TrimSpace(report)), &r) != nil {
		t.Fatalf("%v %s", err, b)
	}
	if r.UID != os.Getuid() || r.GID != os.Getgid() || r.CapEff != "0000000000000000" {
		t.Errorf("the inner stage ran as %d:%d with capabilities %s", r.UID, r.GID, r.CapEff)
	}
	hostMnt, _ := nsID("/proc/self/ns/mnt")
	if r.MntGiven == "" || r.MntGiven == hostMnt || r.MntOwn == r.MntGiven {
		t.Errorf("mount namespaces: the host's %s, pasta's %s, the inner stage's %s", hostMnt, r.MntGiven, r.MntOwn)
	}
	for addr, want := range map[string]string{"45.0.0.7:9": "EPERM", "10.77.0.254:9": "EPERM", "192.168.1.1:9": "EPERM",
		"93.184.215.14:9": "sent", "169.254.1.1:53": "sent", "169.254.1.1:853": "EPERM"} {
		if got := r.Probes[addr]; got != want {
			t.Errorf("udp %s: %s, want %s", addr, got, want)
		}
	}
}

// boxRunning reports which processes run the box program.
func boxRunning(c Config) []int {
	var found []int
	stats, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, p := range stats {
		b, _ := os.ReadFile(p)
		if strings.HasPrefix(string(b), ProgramsDir+"/"+c.Program+"\x00") {
			n, _ := strconv.Atoi(strings.Split(p, "/")[2])
			found = append(found, n)
		}
	}
	return found
}

// gone waits for pid to end.
func gone(pid int) bool {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if unix.Kill(pid, 0) == unix.ESRCH {
			return true
		}
	}
	return false
}

// pasta ends, killed, while nft loads the rules, during setup, and after the
// hub's handshake with the box. While nft loads, the network stage and nft
// both end. During setup, between the launcher's checks and its exec, the
// launcher ends with pasta and leaves no socket. After the handshake, every
// box process ends, a worker the hub started among them, the hub's
// connection closes, and box.sock answers nothing. Each time, a new start then
// succeeds, with a new instance.
func TestPastaKilled(t *testing.T) {
	root := t.TempDir()
	c := layoutAt(t, root)
	realBox(t, &c)
	if err := os.Mkdir(c.Runtime, 0700); err != nil {
		t.Fatal(err)
	}
	job, _ := json.Marshal(c)
	path := SocketPath(c.Runtime, c.ID)
	launch := func(t *testing.T) (*exec.Cmd, io.WriteCloser, int) {
		t.Helper()
		cmd := netStandIn(os.Args[0], "launch-start", "", "launch-nethooked", string(job))
		cmd.Env = append(os.Environ(), "NOCLIP_TEST_START=", "NOCLIP_TEST_NET=")
		in, _ := cmd.StdinPipe()
		out, _ := cmd.StdoutPipe()
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		line, err := bufio.NewReader(out).ReadString('\n')
		var pid int
		if _, err2 := fmt.Sscanf(line, "checked %d", &pid); err != nil || err2 != nil {
			t.Fatalf("the launcher's hook: %q %v", line, err)
		}
		return cmd, in, pid
	}
	handshake := func(t *testing.T) *client.Box {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			b := client.New(path, "")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, err := b.Watch(ctx, 0, 0)
			cancel()
			if err == nil {
				t.Cleanup(func() { b.Close() })
				return b
			}
			b.Close()
		}
		t.Fatal("box.sock never answered")
		return nil
	}
	kill := func(t *testing.T, cmd *exec.Cmd, pids ...int) {
		t.Helper()
		cmd.Process.Kill()
		cmd.Wait()
		for _, pid := range pids {
			if !gone(pid) {
				t.Errorf("process %d outlived pasta", pid)
			}
		}
		if left := boxRunning(c); len(left) > 0 {
			t.Errorf("box processes outlived pasta: %v", left)
		}
		// bubblewrap's processes hold the listener too, and end a moment
		// after the box process.
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			conn, err := net.Dial("unix", path)
			if err != nil {
				break
			}
			conn.Close()
			if time.Now().After(deadline) {
				t.Error("box.sock still answers")
				break
			}
		}
	}

	// While nft loads the rules: an nft that holds its load open, and says
	// its process and its parent's, the network stage's.
	holder := t.TempDir() + "/nft"
	if err := os.WriteFile(holder, []byte("#!/bin/sh\necho \"nft $$ $PPID\"\nexec sleep 60\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := netStandIn(os.Args[0], "launch-start", "", "launch-netinner")
	cmd.Env = append(os.Environ(), "NOCLIP_TEST_START=", "NOCLIP_TEST_NET=nft="+holder)
	out, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	var loader, stage int
	for sc := bufio.NewScanner(out); sc.Scan(); {
		if _, err := fmt.Sscanf(sc.Text(), "nft %d %d", &loader, &stage); err == nil {
			break
		}
	}
	if loader == 0 {
		t.Fatal("the stand-in nft never started")
	}
	kill(t, cmd, loader, stage)

	// During setup.
	cmd, _, launcher := launch(t)
	kill(t, cmd, launcher)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("box.sock after pasta ended during setup: %v", err)
	}

	// The retry, then pasta ends after the handshake, with a worker running:
	// the worker ends, and the hub's connection closes.
	cmd, in, _ := launch(t)
	in.Write([]byte("\n"))
	first := handshake(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	marker := fmt.Sprintf("1000.%d", os.Getpid())
	if _, err := first.Start(ctx, 1, client.Command{Args: []string{"/usr/bin/sleep", marker}}, nil); err != nil {
		t.Fatal(err)
	}
	worker := func() []int {
		var found []int
		stats, _ := filepath.Glob("/proc/[0-9]*/cmdline")
		for _, p := range stats {
			if b, _ := os.ReadFile(p); string(b) == "/usr/bin/sleep\x00"+marker+"\x00" {
				n, _ := strconv.Atoi(strings.Split(p, "/")[2])
				found = append(found, n)
			}
		}
		return found
	}
	var workers []int
	for deadline := time.Now().Add(5 * time.Second); len(workers) == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		workers = worker()
	}
	running := boxRunning(c)
	if len(running) != 1 || len(workers) != 1 {
		t.Fatalf("box processes %v and workers %v, want one of each", running, workers)
	}
	kill(t, cmd, append(running, workers...)...)
	if _, err := first.Watch(ctx, 0, 0); err == nil {
		t.Error("the hub's connection to the ended box still answers")
	}

	// The retry after that.
	cmd, in, _ = launch(t)
	in.Write([]byte("\n"))
	if second := handshake(t); second.Instance() == first.Instance() || second.Instance() == "" {
		t.Errorf("the box's instances: %q, then %q", first.Instance(), second.Instance())
	}
	kill(t, cmd, boxRunning(c)...)
}

// A stand-in for bubblewrap, as launch-fakebwrap: it writes the parent-death
// signal it starts with to pdeathsig in the folder after --chdir, the box's
// home. It runs in init, where the main goroutine is still on the main
// thread: the kernel keeps the signal per thread.
func init() {
	if len(os.Args) < 2 || os.Args[1] != "launch-fakebwrap" {
		return
	}
	var sig int32
	err := unix.Prctl(unix.PR_GET_PDEATHSIG, uintptr(unsafe.Pointer(&sig)), 0, 0, 0)
	if i := slices.Index(os.Args, "--chdir"); err == nil && i > 0 && i+1 < len(os.Args) {
		err = os.WriteFile(os.Args[i+1]+"/pdeathsig", []byte(strconv.Itoa(int(sig))), 0600)
	}
	if err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

// The inner stage execs bubblewrap with the parent-death signal armed on the
// thread that execs it, whatever thread that is: bubblewrap starts with
// SIGKILL armed, here with no network stage before the inner stage to arm
// it first.
func TestRearmed(t *testing.T) {
	root := t.TempDir()
	c := layoutAt(t, root)
	if err := os.Mkdir(c.Runtime, 0700); err != nil {
		t.Fatal(err)
	}
	c.Bwrap = root + "/bwrap"
	script := fmt.Sprintf("#!/bin/sh\nexec %q launch-fakebwrap \"$@\"\n", os.Args[0])
	if err := os.WriteFile(c.Bwrap, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(runJob{Config: c})
	if out, err := exec.Command(os.Args[0], "launch-step", "launch-run", string(b)).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got, err := os.ReadFile(c.Home + "/pdeathsig")
	if err != nil || string(got) != strconv.Itoa(int(unix.SIGKILL)) {
		t.Errorf("bubblewrap started with parent-death signal %q (%v), want SIGKILL", got, err)
	}
}
