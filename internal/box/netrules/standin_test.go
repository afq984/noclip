package netrules

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The stand-in test runs the test binary as three helpers:
//   - the stand-in host, in a user and network namespace of its own, root
//     there: it gives itself addresses, reads them with HostPrefixes, and
//     generates the rules from them;
//   - the box, in a network namespace of its own below the stand-in host's
//     user namespace: it loads the rules with nft, as the network stage
//     will, and probes what they let through;
//   - the peer, in another network namespace joined to the box's by a veth
//     pair: the box's gateway and LAN neighbour, with a "public" address.
func TestMain(m *testing.M) {
	// Helpers built with the race detector otherwise sleep a second on exit.
	os.Setenv("GORACE", "atexit_sleep_ms=0")
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "netrules-host":
			report(hostMain())
		case "netrules-box":
			report(boxMain())
		case "netrules-peer":
			peerMain()
		}
	}
	os.Exit(m.Run())
}

const (
	unshare = "/usr/bin/unshare"
	nsenter = "/usr/bin/nsenter"
	ipCmd   = "/usr/bin/ip"
	nft     = "/usr/bin/nft"
	port    = 47300 // where the peer listens over TCP, besides DNS's ports
)

// The ports the peer answers on: TCP connections, and UDP by echoing.
var (
	peerTCP = []int{port, 53, 853, 54}
	peerUDP = []int{9, 53, 853, 54}
)

// The stand-in host's addresses: on loopback, a public alias for each
// family, one of them with 853 in it, which is no port; on h0, its LAN; on h1, a public-range address and a point-to-point
// address for each family, whose two ends differ. Up, h0 and h1 also get
// link-local addresses.
var hostSetup = [][]string{
	{"link", "set", "lo", "up"},
	{"addr", "add", "52.0.0.9/32", "dev", "lo"},
	{"-6", "addr", "add", "2a00:9::9/128", "dev", "lo"},
	{"-6", "addr", "add", "2a00:853::1/64", "dev", "lo"},
	{"link", "add", "h0", "type", "dummy"},
	{"addr", "add", "10.99.0.1/24", "dev", "h0"},
	{"-6", "addr", "add", "2a00:1::1/64", "dev", "h0", "nodad"},
	{"link", "set", "h0", "up"},
	{"link", "add", "h1", "type", "dummy"},
	{"addr", "add", "45.0.0.7/32", "dev", "h1"},
	{"addr", "add", "45.1.0.1", "peer", "45.2.0.2/32", "dev", "h1"},
	{"-6", "addr", "add", "2a00:5::1", "peer", "2a00:6::2/128", "dev", "h1", "nodad"},
	{"link", "set", "h1", "up"},
}

// The box copies the host's LAN addresses, as pasta does. The peer is its
// gateway, holds the "public" addresses, and holds the forwarder's address, as
// pasta answers it.
var (
	boxAddrs    = []string{"10.99.0.1", "2a00:1::1"}
	gateway6    = netip.MustParseAddr("2a00:1::fe")
	peerPublic4 = netip.MustParseAddr("93.184.215.14")
	peerPublic6 = netip.MustParseAddr("2a00:2::5")
	peerSetup   = [][]string{
		{"link", "set", "lo", "up"},
		{"addr", "add", "10.99.0.254/24", "dev", "vp0"},
		{"addr", "add", peerPublic4.String() + "/32", "dev", "vp0"},
		{"addr", "add", Forwarder.String() + "/32", "dev", "vp0"},
		{"-6", "addr", "add", gateway6.String() + "/64", "dev", "vp0", "nodad"},
		{"-6", "addr", "add", peerPublic6.String() + "/128", "dev", "vp0", "nodad"},
		{"link", "set", "vp0", "up"},
	}
)

type hostReport struct {
	Prefixes []string // HostPrefixes
	Rules    string   // Ruleset's, for them
	IP       []string // every local and peer address `ip -j addr` lists, as its network
	Box      boxReport
	Error    string
}

type boxJob struct {
	Rules string
	Host  []string
}

// probe is one packet the box sends.
type probe struct {
	Proto  string // udp or tcp
	Addr   string // address and port
	Zone   string // interface, for a link-local address
	Check  bool   // a verdict the design's blocks and Refused predict: the packet leaves the box, and isn't DNS
	Own    bool   // to the box's own address, through its loopback
	Answer bool   // the peer holds the address and answers on the port
}

type boxReport struct {
	Control   map[string]string // by probe, without the rules: "sent", "answered", "connected", or the error's name
	Results   map[string]string // the same, with the rules
	Probes    []probe
	Unicast   int    // neighbour solicitations to the gateway that passed the box's rules
	Multicast int    // and those to a multicast address
	Neigh     string // the gateway's neighbour entry afterwards
	Public    []string
	Error     string
}

func report(v any, err error) {
	if err != nil {
		switch r := v.(type) {
		case *hostReport:
			r.Error = err.Error()
		case *boxReport:
			r.Error = err.Error()
		}
	}
	json.NewEncoder(os.Stdout).Encode(v)
	os.Exit(0)
}

func self() string {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return exe
}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, out)
	}
	return nil
}

func hostMain() (*hostReport, error) {
	r := &hostReport{}
	for _, args := range hostSetup {
		if err := run(ipCmd, args...); err != nil {
			return r, err
		}
	}
	host, err := HostPrefixes()
	if err != nil {
		return r, err
	}
	for _, p := range host {
		r.Prefixes = append(r.Prefixes, p.String())
	}
	out, err := exec.Command(ipCmd, "-j", "addr", "show").Output()
	if err != nil {
		return r, err
	}
	var links []struct {
		AddrInfo []struct {
			Local, Address string
			Prefixlen      int
		} `json:"addr_info"`
	}
	if err := json.Unmarshal(out, &links); err != nil {
		return r, err
	}
	for _, l := range links {
		for _, a := range l.AddrInfo {
			for _, s := range []string{a.Local, a.Address} {
				if s != "" {
					r.IP = append(r.IP, netip.PrefixFrom(netip.MustParseAddr(s), a.Prefixlen).Masked().String())
				}
			}
		}
	}
	if r.Rules, err = Ruleset(host); err != nil {
		return r, err
	}
	job, _ := json.Marshal(boxJob{Rules: r.Rules, Host: r.Prefixes})
	cmd := exec.Command(unshare, "--net", "--", self(), "netrules-box")
	cmd.Stdin = strings.NewReader(string(job))
	cmd.Stderr = os.Stderr
	out, err = cmd.Output()
	if err == nil {
		err = json.Unmarshal(out, &r.Box)
	}
	return r, err
}

// peerMain answers on its ports in a network namespace of its own, once the
// box has joined it, until its input closes: it accepts TCP connections and
// echoes UDP datagrams.
func peerMain() {
	os.WriteFile("/proc/sys/net/ipv6/conf/default/accept_dad", []byte("0"), 0)
	for _, n := range peerTCP {
		l, err := net.Listen("tcp", fmt.Sprintf("[::]:%d", n))
		if err != nil {
			fmt.Println("peer:", err)
			os.Exit(1)
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				c.Close()
			}
		}()
	}
	for _, n := range peerUDP {
		c, err := net.ListenPacket("udp", fmt.Sprintf("[::]:%d", n))
		if err != nil {
			fmt.Println("peer:", err)
			os.Exit(1)
		}
		go func() {
			b := make([]byte, 64)
			for {
				n, from, err := c.ReadFrom(b)
				if err != nil {
					return
				}
				c.WriteTo(b[:n], from)
			}
		}()
	}
	fmt.Println("ready")
	io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func boxMain() (*boxReport, error) {
	r := &boxReport{Control: map[string]string{}, Results: map[string]string{}}
	var job boxJob
	if err := json.NewDecoder(os.Stdin).Decode(&job); err != nil {
		return r, err
	}
	host := make([]netip.Prefix, len(job.Host))
	for i, s := range job.Host {
		host[i] = netip.MustParsePrefix(s)
	}
	// The peer, in a network namespace of its own.
	peer := exec.Command(unshare, "--net", "--", self(), "netrules-peer")
	in, _ := peer.StdinPipe()
	outPipe, _ := peer.StdoutPipe()
	peer.Stderr = os.Stderr
	if err := peer.Start(); err != nil {
		return r, err
	}
	defer peer.Wait()
	defer in.Close()
	if line, _ := bufio.NewReader(outPipe).ReadString('\n'); line != "ready\n" {
		return r, fmt.Errorf("the peer: %q", line)
	}
	pid := strconv.Itoa(peer.Process.Pid)
	os.WriteFile("/proc/sys/net/ipv6/conf/default/accept_dad", []byte("0"), 0)
	for _, args := range [][]string{
		{"link", "set", "lo", "up"},
		{"link", "add", "vb0", "type", "veth", "peer", "name", "vp0", "netns", pid},
		{"addr", "add", boxAddrs[0] + "/24", "dev", "vb0"},
		{"-6", "addr", "add", boxAddrs[1] + "/64", "dev", "vb0", "nodad"},
		{"link", "set", "vb0", "up"},
		{"route", "add", "default", "via", "10.99.0.254"},
		{"-6", "route", "add", "default", "via", gateway6.String()},
	} {
		if err := run(ipCmd, args...); err != nil {
			return r, err
		}
	}
	for _, args := range peerSetup {
		if err := run(nsenter, slices.Concat([]string{"-t", pid, "-n", ipCmd}, args)...); err != nil {
			return r, err
		}
	}
	// Public traffic resolves the gateway, once the link carries IPv6.
	ready := probe{Proto: "tcp", Addr: netip.AddrPortFrom(peerPublic6, port).String()}
	for deadline := time.Now().Add(5 * time.Second); send(ready) != "connected" && time.Now().Before(deadline); {
		time.Sleep(100 * time.Millisecond)
	}
	// Every probe first without the rules: the control.
	r.Probes = probes(host)
	for _, p := range r.Probes {
		r.Control[key(p)] = send(p)
	}
	// The rules, as the network stage loads them; then a table that counts
	// the neighbour solicitations the rules let through, since its chain runs
	// after theirs.
	for _, rules := range []string{job.Rules, fmt.Sprintf(`table inet watch {
  chain c {
    type filter hook output priority 100; policy accept;
    icmpv6 type nd-neighbor-solicit ip6 daddr %s counter
    icmpv6 type nd-neighbor-solicit ip6 daddr ff02::/16 counter
  }
}
`, gateway6)} {
		cmd := exec.Command(nft, "-f", "-")
		cmd.Stdin = strings.NewReader(rules)
		if out, err := cmd.CombinedOutput(); err != nil {
			return r, fmt.Errorf("nft -f: %v: %s", err, out)
		}
	}
	// The first allowed connection resolves the gateway afresh, by multicast,
	// with both tables in place: the counting table's control.
	if err := run(ipCmd, "-6", "neigh", "del", gateway6.String(), "dev", "vb0"); err != nil {
		return r, err
	}
	r.Public = append(r.Public, send(ready))
	for _, p := range r.Probes {
		r.Results[key(p)] = send(p)
	}

	// Neighbour discovery: the gateway's entry made stale, then public
	// traffic through it makes the kernel probe the gateway by unicast.
	os.WriteFile("/proc/sys/net/ipv6/neigh/vb0/delay_first_probe_time", []byte("1"), 0)
	out, err := exec.Command(ipCmd, "-6", "neigh", "show", gateway6.String(), "dev", "vb0").Output()
	f := strings.Fields(string(out))
	i := slices.Index(f, "lladdr")
	if err != nil || i < 0 || i+1 >= len(f) {
		return r, fmt.Errorf("the gateway's neighbour entry: %q %v", out, err)
	}
	if err := run(ipCmd, "-6", "neigh", "replace", gateway6.String(), "lladdr", f[i+1], "dev", "vb0", "nud", "stale"); err != nil {
		return r, err
	}
	for range 30 {
		send(probe{Proto: "udp", Addr: netip.AddrPortFrom(peerPublic6, 9).String()})
		time.Sleep(100 * time.Millisecond)
	}
	out, _ = exec.Command(ipCmd, "-6", "neigh", "show", gateway6.String(), "dev", "vb0").Output()
	if f := strings.Fields(string(out)); len(f) > 0 {
		r.Neigh = f[len(f)-1]
	}
	out, err = exec.Command(nft, "list", "table", "inet", "watch").CombinedOutput()
	if err != nil {
		return r, fmt.Errorf("nft list: %v: %s", err, out)
	}
	for _, m := range regexp.MustCompile(`daddr (\S+) counter packets (\d+)`).FindAllStringSubmatch(string(out), -1) {
		n, _ := strconv.Atoi(m[2])
		if m[1] == gateway6.String() {
			r.Unicast = n
		} else {
			r.Multicast = n
		}
	}
	r.Public = append(r.Public, send(ready))
	return r, nil
}

func key(p probe) string { return p.Proto + " " + p.Addr + p.Zone }

// probes lists what the box sends: the edges of each of the design's blocks
// and of 2000::/3, an address in each host prefix, the peer's addresses in
// the forms an address can take, the box's own addresses, and DNS by port
// and destination.
func probes(host []netip.Prefix) []probe {
	peerHolds := map[netip.Addr]bool{peerPublic4: true, peerPublic6: true, gateway6: true, Forwarder: true,
		netip.MustParseAddr("10.99.0.254"): true}
	var ps []probe
	add := func(proto string, a netip.Addr, port uint16, check bool) {
		p := probe{Proto: proto, Addr: netip.AddrPortFrom(a, port).String(), Check: check}
		p.Answer = peerHolds[a.Unmap()] && slices.Contains(map[string][]int{"tcp": peerTCP, "udp": peerUDP}[proto], int(port))
		if a.Is6() && a.IsLinkLocalUnicast() {
			p.Zone = "vb0"
		}
		ps = append(ps, p)
	}
	// Addresses the kernel never sends out of the box: the unspecified and
	// broadcast addresses, and its own.
	skip := func(a netip.Addr) bool {
		return a.IsUnspecified() || a == netip.MustParseAddr("255.255.255.255") || a.IsLoopback() ||
			slices.Contains(boxAddrs, a.String())
	}
	targets := edges()
	for _, p := range host {
		a := p.Masked().Addr()
		if p.Bits() < a.BitLen() {
			// Past the network address, and off an IPv4 broadcast address.
			a = a.Next()
		}
		targets = append(targets, a)
	}
	for _, s := range []string{peerPublic4.String(), peerPublic6.String(), "::ffff:" + peerPublic4.String(), "::ffff:10.99.0.254",
		"64:ff9b::5db8:d70e", "fd00:9::5", gateway6.String(), "10.99.0.254"} {
		targets = append(targets, netip.MustParseAddr(s))
	}
	for _, a := range targets {
		if !skip(a) {
			add("udp", a, 9, true)
		}
	}
	for _, s := range []string{peerPublic4.String(), peerPublic6.String(), "10.99.0.254", gateway6.String()} {
		add("tcp", netip.MustParseAddr(s), port, true)
	}
	for _, s := range []string{"127.0.0.1", "::1", boxAddrs[0], boxAddrs[1]} {
		add("udp", netip.MustParseAddr(s), 9, false)
		ps[len(ps)-1].Own = true
	}
	for _, proto := range []string{"udp", "tcp"} {
		for _, a := range []netip.AddrPort{netip.AddrPortFrom(Forwarder, 53), netip.AddrPortFrom(Forwarder, 853),
			netip.AddrPortFrom(Forwarder, 54), netip.AddrPortFrom(peerPublic4, 53), netip.AddrPortFrom(peerPublic6, 53)} {
			add(proto, a.Addr(), a.Port(), false)
		}
	}
	return ps
}

// send sends one probe and says what came of it: a UDP datagram "answered"
// if the peer echoed it, else "sent"; a TCP connection "connected", or "sent"
// if its SYN left with no answer; or the error's name. A refused IPv6
// connection fails only on the SYN's first retransmission, a second after it
// starts, so TCP waits three.
func send(p probe) string {
	ap := netip.MustParseAddrPort(p.Addr)
	if p.Proto == "tcp" {
		c, err := net.DialTimeout("tcp", ap.String(), 3*time.Second)
		var ne net.Error
		switch {
		case err == nil:
			c.Close()
			return "connected"
		case errors.As(err, &ne) && ne.Timeout():
			return "sent"
		}
		return errName(err)
	}
	family := unix.AF_INET
	var sa unix.Sockaddr
	if ap.Addr().Is4() {
		sa = &unix.SockaddrInet4{Port: int(ap.Port()), Addr: ap.Addr().As4()}
	} else {
		// IPv4-mapped addresses go through an IPv6 socket, as a dual-stack
		// program sends them.
		family = unix.AF_INET6
		sa6 := &unix.SockaddrInet6{Port: int(ap.Port()), Addr: ap.Addr().As16()}
		if p.Zone != "" {
			ifi, err := net.InterfaceByName(p.Zone)
			if err != nil {
				return err.Error()
			}
			sa6.ZoneId = uint32(ifi.Index)
		}
		sa = sa6
	}
	fd, err := unix.Socket(family, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return errName(err)
	}
	defer unix.Close(fd)
	if family == unix.AF_INET6 {
		unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_V6ONLY, 0)
	}
	if err := unix.Sendto(fd, []byte("x"), 0, sa); err != nil {
		return errName(err)
	}
	if !p.Answer {
		return "sent"
	}
	unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 1})
	if n, _, err := unix.Recvfrom(fd, make([]byte, 8), 0); err == nil && n == 1 {
		return "answered"
	}
	return "sent"
}

func errName(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return unix.ErrnoName(errno)
	}
	return err.Error()
}

// wantChain is the design's chain, in order (docs/design/boxes.md, "The
// rules").
var wantChain = []string{
	"chain output {",
	"type filter hook output priority filter; policy drop;",
	`oifname "lo" accept`,
	"icmpv6 type { nd-neighbor-solicit, nd-neighbor-advert, nd-router-solicit } ip6 hoplimit 255 accept",
	"ip daddr 169.254.1.1 meta l4proto { tcp, udp } th dport 53 accept",
	"meta l4proto { tcp, udp } th dport 53 reject with icmpx admin-prohibited",
	"ip daddr @blocked4 reject with icmpx admin-prohibited",
	"ip6 daddr @blocked6 reject with icmpx admin-prohibited",
	"meta nfproto ipv4 accept",
	"ip6 daddr 2000::/3 accept",
	"reject with icmpx admin-prohibited",
	"}",
}

var setLine = regexp.MustCompile(`set (blocked4|blocked6) \{ type (ipv4_addr|ipv6_addr); flags interval; auto-merge;\s*elements = \{ ([^}]*) \} \}`)

// checkRules compares the rules with the design: the chain line by line, in
// order, and each set as the design's blocks and the host's prefixes of its
// family.
func checkRules(t *testing.T, rules string, host []netip.Prefix) {
	t.Helper()
	var chain []string
	in := false
	for _, l := range strings.Split(rules, "\n") {
		l = strings.TrimSpace(l)
		in = in || l == "chain output {"
		if in {
			chain = append(chain, l)
			if l == "}" {
				break
			}
		}
	}
	if !slices.Equal(chain, wantChain) {
		t.Errorf("the chain is\n%s\nwant\n%s", strings.Join(chain, "\n"), strings.Join(wantChain, "\n"))
	}
	want := map[string][]string{}
	for _, s := range designBlocks {
		p := netip.MustParsePrefix(s)
		f := map[bool]string{true: "blocked4", false: "blocked6"}[p.Addr().Is4()]
		want[f] = append(want[f], p.String())
	}
	for _, p := range host {
		f := map[bool]string{true: "blocked4", false: "blocked6"}[p.Addr().Is4()]
		want[f] = append(want[f], p.String())
	}
	sets := setLine.FindAllStringSubmatch(rules, -1)
	if len(sets) != 2 || sets[0][2] != "ipv4_addr" || sets[1][2] != "ipv6_addr" {
		t.Fatalf("want the sets blocked4 and blocked6, in that order:\n%s", rules)
	}
	for _, m := range sets {
		got := slices.Sorted(slices.Values(strings.Split(m[3], ", ")))
		if w := slices.Sorted(slices.Values(want[m[1]])); !slices.Equal(slices.Compact(got), slices.Compact(w)) {
			t.Errorf("%s holds %v, want %v", m[1], got, w)
		}
	}
}

// The stand-in host's addresses, read with HostPrefixes, become the rules,
// which the kernel then applies in a box's network namespace:
//   - every address the host has is read, as `ip -j addr` also lists it: the
//     loopback aliases, both ends of each point-to-point address, the
//     link-local prefixes;
//   - the rules hold the design's chain, in order, and sets of the design's
//     blocks and the host's prefixes;
//   - every packet that leaves the box meets the design's verdict, which
//     Refused also gives: at the edges of each block, and to the host's
//     addresses and the LAN, refused with the error that names the rules;
//     and each refusal is paired with its control, the same probe without
//     the rules, which goes out, or reaches the peer where it answers;
//   - DNS passes only as TCP or UDP port 53 to the forwarder, which the
//     peer holds, and must reach it over both;
//   - neighbour discovery passes: a stale gateway is probed by unicast and
//     refreshed, with public traffic flowing before and after.
func TestStandIn(t *testing.T) {
	for _, tool := range []string{unshare, nsenter, ipCmd, nft} {
		if _, err := os.Stat(tool); err != nil {
			t.Fatalf("the test needs %s: %v", tool, err)
		}
	}
	cmd := exec.Command(unshare, "--user", "--map-root-user", "--net", "--", self(), "netrules-host")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	var r hostReport
	if err == nil {
		err = json.Unmarshal(out, &r)
	}
	if err != nil {
		t.Fatalf("the stand-in host: %v: %s", err, out)
	}
	if r.Error != "" || r.Box.Error != "" {
		t.Fatalf("the stand-in host: %s; the box: %s", r.Error, r.Box.Error)
	}
	t.Logf("HostPrefixes: %v", r.Prefixes)

	// Read: every address, as iproute2 lists it too.
	for _, want := range []string{"52.0.0.9/32", "2a00:9::9/128", "2a00:853::/64", "127.0.0.0/8", "::1/128", "10.99.0.0/24", "2a00:1::/64",
		"45.0.0.7/32", "45.1.0.1/32", "45.2.0.2/32", "2a00:5::1/128", "2a00:6::2/128", "fe80::/64"} {
		if !slices.Contains(r.Prefixes, want) {
			t.Errorf("HostPrefixes lacks %s", want)
		}
	}
	slices.Sort(r.IP)
	ip := slices.Compact(r.IP)
	got := slices.Sorted(slices.Values(r.Prefixes))
	if !slices.Equal(got, ip) {
		t.Errorf("HostPrefixes %v, `ip -j addr` %v", got, ip)
	}

	host := make([]netip.Prefix, len(r.Prefixes))
	for i, s := range r.Prefixes {
		host[i] = netip.MustParsePrefix(s)
	}
	checkRules(t, r.Rules, host)

	// The kernel's verdicts, each paired with its control: without the
	// rules, every probe goes out, and the peer answers where it listens.
	denial := func(p probe) string {
		a := netip.MustParseAddrPort(p.Addr).Addr()
		switch {
		case p.Proto == "udp":
			return "EPERM"
		case a.Unmap().Is4():
			return "EHOSTUNREACH"
		}
		return "EACCES"
	}
	success := func(p probe) string {
		switch {
		case !p.Answer:
			return "sent"
		case p.Proto == "tcp":
			return "connected"
		}
		return "answered"
	}
	for _, p := range r.Box.Probes {
		control, got := r.Box.Control[key(p)], r.Box.Results[key(p)]
		t.Logf("%s: %s without the rules, %s with them", key(p), control, got)
		if p.Own {
			if got != "sent" {
				t.Errorf("%s: %s, want sent through the box's loopback", key(p), got)
			}
			continue
		}
		if control != success(p) {
			t.Errorf("%s: %s without the rules, want %s", key(p), control, success(p))
		}
		if !p.Check {
			continue
		}
		a := netip.MustParseAddrPort(p.Addr).Addr()
		want := success(p)
		if designRefused(a, host) {
			want = denial(p)
		}
		if got != want {
			t.Errorf("%s: %s with the rules, want %s", key(p), got, want)
		}
		if Refused(a, host) != designRefused(a, host) {
			t.Errorf("%s: Refused says %v", key(p), Refused(a, host))
		}
	}
	for k, want := range map[string]string{
		// The host's own addresses, each kind, and the LAN.
		"udp 52.0.0.9:9": "EPERM", "udp [2a00:9::9]:9": "EPERM", "udp 45.0.0.7:9": "EPERM", "udp 45.1.0.1:9": "EPERM",
		"udp 45.2.0.2:9": "EPERM", "udp [2a00:5::1]:9": "EPERM", "udp [2a00:6::2]:9": "EPERM", "udp 10.99.0.254:9": "EPERM",
		"udp [2a00:1::fe]:9": "EPERM", "udp [::ffff:10.99.0.254]:9": "EPERM",
		"tcp 10.99.0.254:47300": "EHOSTUNREACH", "tcp [2a00:1::fe]:47300": "EACCES",
		// Public addresses, and the forms that aren't.
		"udp 93.184.215.14:9": "answered", "udp [2a00:2::5]:9": "answered", "udp [::ffff:93.184.215.14]:9": "answered",
		"tcp 93.184.215.14:47300": "connected", "tcp [2a00:2::5]:47300": "connected",
		"udp [64:ff9b::5db8:d70e]:9": "EPERM", "udp [fd00:9::5]:9": "EPERM",
		// DNS: only port 53 to the forwarder, over UDP and TCP.
		"udp 169.254.1.1:53": "answered", "tcp 169.254.1.1:53": "connected",
		"udp 169.254.1.1:853": "EPERM", "udp 169.254.1.1:54": "EPERM", "udp 93.184.215.14:53": "EPERM", "udp [2a00:2::5]:53": "EPERM",
		"tcp 169.254.1.1:853": "EHOSTUNREACH", "tcp 169.254.1.1:54": "EHOSTUNREACH", "tcp 93.184.215.14:53": "EHOSTUNREACH",
		"tcp [2a00:2::5]:53": "EACCES",
	} {
		if got := r.Box.Results[k]; got != want {
			t.Errorf("%s: %s, want %s", k, got, want)
		}
	}

	// Neighbour discovery.
	t.Logf("neighbour solicitations through the rules: %d unicast to the gateway, %d multicast; the entry: %s; public: %v",
		r.Box.Unicast, r.Box.Multicast, r.Box.Neigh, r.Box.Public)
	if r.Box.Multicast == 0 {
		t.Error("no multicast solicitation counted: the counting table sees nothing")
	}
	if r.Box.Unicast == 0 {
		t.Error("no unicast solicitation to the gateway passed the rules")
	}
	if r.Box.Neigh != "REACHABLE" || !slices.Equal(r.Box.Public, []string{"connected", "connected"}) {
		t.Errorf("the gateway's entry is %s and public traffic %v; want REACHABLE and connected twice", r.Box.Neigh, r.Box.Public)
	}
}
