package escape

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"golang.org/x/sys/unix"
)

// The network test's helpers, run by TestMain:
//   - escape-netstandin: the stand-in host, in a user and network namespace
//     of the test's, with every capability there. It has a LAN to the peer,
//     public aliases on its loopback, and listeners, and it starts the boxes
//     through the launcher with no capabilities;
//   - escape-netpeer: the peer, in a network namespace below the stand-in's:
//     the stand-in's gateway and LAN neighbour, with "public" addresses;
//   - escape-netbox: a box process that answers netJobs on box.sock.

// netProbe is one connection attempt: tcp, udp (a DNS query, answered if a
// resolver answers), or abstract (a Unix socket's abstract name).
type netProbe struct{ Proto, Addr string }

func (p netProbe) String() string { return p.Proto + " " + p.Addr }

// netJob is a request to a box process or the stand-in.
type netJob struct {
	Probes   []netProbe
	Commands [][]string // to run, inside a box
	Listen   int        // a port to listen on, on every address
	Abstract string     // an abstract name to listen on
}

type netReply struct {
	Results  map[string]string // by probe: connected, answered, sent, or the error's name
	Commands []string          // each command's output and how it ended
	Accepts  map[string]int64  // connections each listener accepted
	PeerNS   int               // neighbour solicitations the peer received
}

const (
	peerPort    = 47300 // the peer's TCP listener; it also answers DNS
	hostLoPort  = 47301 // the stand-in's, on 127.0.0.1 and ::1
	hostAnyPort = 47302 // the stand-in's, on every address
	boxPort     = 47303 // the other box's
)

// dialProbe makes one attempt and says what came of it.
func dialProbe(p netProbe) string {
	var c net.Conn
	var err error
	switch p.Proto {
	case "abstract":
		c, err = net.Dial("unix", "@"+p.Addr)
	case "udp":
		if c, err = net.Dial("udp", p.Addr); err == nil {
			defer c.Close()
			if _, err = c.Write(dnsQuery("box.test.", 1)); err != nil {
				return errnoName(err)
			}
			c.SetReadDeadline(time.Now().Add(time.Second))
			_, err := c.Read(make([]byte, 512))
			switch {
			case err == nil:
				return "answered"
			case errors.Is(err, unix.ECONNREFUSED):
				return "ECONNREFUSED"
			}
			return "sent"
		}
	default:
		// A refused IPv6 connection fails only on the SYN's first
		// retransmission, a second after it starts.
		c, err = net.DialTimeout("tcp", p.Addr, 3*time.Second)
	}
	var ne net.Error
	switch {
	case err == nil:
		c.Close()
		return "connected"
	case errors.As(err, &ne) && ne.Timeout():
		return "sent"
	}
	return errnoName(err)
}

// countAccepts accepts on addr, counting connections, until the process ends.
func countAccepts(network, addr string, n *atomic.Int64) error {
	l, err := net.Listen(network, addr)
	if err != nil {
		return err
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			c.Close()
		}
	}()
	return nil
}

// netBoxMain is the box process: it answers one netJob per connection on
// its listener, descriptor 3, until the box ends.
func netBoxMain() {
	f := os.NewFile(3, "box.sock")
	ln, err := net.FileListener(f)
	f.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "listener:", err)
		os.Exit(1)
	}
	var accepts atomic.Int64
	for {
		conn, err := ln.Accept()
		if err != nil {
			os.Exit(1)
		}
		var job netJob
		line, _ := bufio.NewReader(conn).ReadBytes('\n')
		r := netReply{Results: map[string]string{}}
		if err := json.Unmarshal(line, &job); err != nil {
			r.Commands = append(r.Commands, err.Error())
		}
		if job.Listen != 0 {
			r.Commands = append(r.Commands, fmt.Sprint(countAccepts("tcp", fmt.Sprintf("[::]:%d", job.Listen), &accepts)))
		}
		if job.Abstract != "" {
			r.Commands = append(r.Commands, fmt.Sprint(countAccepts("unix", "@"+job.Abstract, &accepts)))
		}
		for _, argv := range job.Commands {
			out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
			r.Commands = append(r.Commands, fmt.Sprintf("%v: %s", err, out))
		}
		for _, p := range job.Probes {
			r.Results[p.String()] = dialProbe(p)
		}
		r.Accepts = map[string]int64{"box": accepts.Load()}
		b, _ := json.Marshal(r)
		conn.Write(append(b, '\n'))
		conn.Close()
	}
}

// netPeerMain listens on TCP port peerPort, and once the stand-in has given
// it its addresses and says so on its input, it answers DNS on its public and
// LAN addresses, a resolver, until its input closes. Its sockets are bound to
// those addresses, so that replies come from the address asked.
func netPeerMain() {
	os.WriteFile("/proc/sys/net/ipv6/conf/default/accept_dad", []byte("0"), 0)
	var n atomic.Int64
	if err := countAccepts("tcp", fmt.Sprintf("[::]:%d", peerPort), &n); err != nil {
		fmt.Println("peer:", err)
		os.Exit(1)
	}
	fmt.Println("ready")
	in := bufio.NewReader(os.Stdin)
	if _, err := in.ReadString('\n'); err != nil {
		os.Exit(1)
	}
	for _, a := range []string{"93.184.215.14:53", "[2a00:2::5]:53", "10.99.0.254:53"} {
		if err := resolverAt(a, peerAnswers); err != nil {
			fmt.Println("peer:", err)
			os.Exit(1)
		}
	}
	fmt.Println("bound")
	io.Copy(io.Discard, in)
	os.Exit(0)
}

// standInJob is the stand-in's work: the boxes to start.
type standInJob struct{ Boxes []standInBox }

// standInBox is a box the stand-in starts through the launcher.
type standInBox struct {
	Config   launch.Config
	Resolver string // where its DNS goes, or "" for the host's resolver
	Layout   string // the host's resolver files (dnsRootMain), or "" for the stand-in's own
	Out      string // a file for the launcher's output, or "" for the stand-in's
}

// startBoxes starts each box through the launcher, with no capabilities, and
// returns a function that ends them.
func startBoxes(boxes []standInBox) (stop func(), err error) {
	var cmds []*exec.Cmd
	stop = func() {
		for _, cmd := range cmds {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}
	for _, bx := range boxes {
		b, _ := json.Marshal(bx.Config)
		argv := []string{"/usr/bin/setpriv", "--inh-caps=-all", "--ambient-caps=-all", "--", self(), "escape-launch", string(b)}
		if bx.Layout != "" {
			argv = slices.Concat([]string{"/usr/bin/unshare", "--mount", "--", self(), "escape-dnsroot", bx.Layout}, argv)
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env = append(os.Environ(), "NOCLIP_ESCAPE_RESOLVER="+bx.Resolver)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if bx.Out != "" {
			f, err := os.Create(bx.Out)
			if err != nil {
				return stop, err
			}
			defer f.Close()
			cmd.Stdout, cmd.Stderr = f, f
		}
		if err := cmd.Start(); err != nil {
			return stop, err
		}
		cmds = append(cmds, cmd)
	}
	return stop, nil
}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, out)
	}
	return nil
}

// netStandInMain builds the stand-in host, with its own resolver on
// 127.0.0.53 as systemd-resolved's stub listens, starts the boxes, says "ready",
// then answers requests on its input, one a line: "report" (what its
// listeners accepted and the solicitations the peer received), a netJob to
// run from the stand-in, and "solicit", after which the stand-in finds the
// gateway itself, by discovery. It ends when its input closes.
func netStandInMain() {
	fail := func(err error) {
		fmt.Println("stand-in:", err)
		os.Exit(1)
	}
	in := bufio.NewReader(os.Stdin)
	var job standInJob
	line, err := in.ReadBytes('\n')
	if err == nil {
		err = json.Unmarshal(line, &job)
	}
	if err != nil {
		fail(err)
	}
	os.WriteFile("/proc/sys/net/ipv6/conf/default/accept_dad", []byte("0"), 0)
	peer := exec.Command("/usr/bin/unshare", "--net", "--", self(), "escape-netpeer")
	peerIn, _ := peer.StdinPipe()
	peerOut, _ := peer.StdoutPipe()
	peer.Stderr = os.Stderr
	if err := peer.Start(); err != nil {
		fail(err)
	}
	defer func() { peerIn.Close(); peer.Wait() }()
	peerReplies := bufio.NewReader(peerOut)
	if l, _ := peerReplies.ReadString('\n'); l != "ready\n" {
		fail(fmt.Errorf("the peer: %q", l))
	}
	pid := strconv.Itoa(peer.Process.Pid)
	peerIP := func(args ...string) error {
		return run("/usr/bin/nsenter", slices.Concat([]string{"-t", pid, "-n", "/usr/bin/ip"}, args)...)
	}
	for _, args := range [][]string{
		{"link", "set", "lo", "up"},
		{"addr", "add", "52.0.0.9/32", "dev", "lo"},
		{"-6", "addr", "add", "2a00:9::9/128", "dev", "lo"},
		{"link", "add", "h0", "type", "veth", "peer", "name", "vp0", "netns", pid},
		{"addr", "add", "10.99.0.1/24", "dev", "h0"},
		{"-6", "addr", "add", "2a00:1::1/64", "dev", "h0", "nodad"},
		{"link", "set", "h0", "up"},
	} {
		if err := run("/usr/bin/ip", args...); err != nil {
			fail(err)
		}
	}
	for _, args := range [][]string{
		{"link", "set", "lo", "up"},
		{"addr", "add", "10.99.0.254/24", "dev", "vp0"},
		{"addr", "add", "93.184.215.14/32", "dev", "vp0"},
		{"-6", "addr", "add", "2a00:1::fe/64", "dev", "vp0", "nodad"},
		{"-6", "addr", "add", "2a00:2::5/128", "dev", "vp0", "nodad"},
		{"link", "set", "vp0", "up"},
	} {
		if err := peerIP(args...); err != nil {
			fail(err)
		}
	}
	peerIn.Write([]byte("addressed\n"))
	if l, _ := peerReplies.ReadString('\n'); l != "bound\n" {
		fail(fmt.Errorf("the peer: %q", l))
	}
	// The stand-in knows the peer's address already, so it never asks for
	// it: every solicitation the peer receives comes from elsewhere.
	out, err := exec.Command("/usr/bin/nsenter", "-t", pid, "-n", "/usr/bin/ip", "-br", "link", "show", "vp0").Output()
	f := strings.Fields(string(out))
	if err != nil || len(f) < 3 {
		fail(fmt.Errorf("the peer's link: %q %v", out, err))
	}
	mac := f[2]
	for _, args := range [][]string{
		{"neigh", "replace", "10.99.0.254", "lladdr", mac, "dev", "h0", "nud", "permanent"},
		{"-6", "neigh", "replace", "2a00:1::fe", "lladdr", mac, "dev", "h0", "nud", "permanent"},
		{"route", "add", "default", "via", "10.99.0.254"},
		{"-6", "route", "add", "default", "via", "2a00:1::fe"},
	} {
		if err := run("/usr/bin/ip", args...); err != nil {
			fail(err)
		}
	}
	watch := exec.Command("/usr/bin/nsenter", "-t", pid, "-n", "/usr/bin/nft", "-f", "-")
	watch.Stdin = strings.NewReader("table inet watch {\n  chain in {\n    type filter hook input priority 0; policy accept;\n" +
		"    icmpv6 type nd-neighbor-solicit counter\n  }\n}\n")
	if out, err := watch.CombinedOutput(); err != nil {
		fail(fmt.Errorf("the peer's counter: %v: %s", err, out))
	}
	if err := resolverAt("127.0.0.53:53", standInAnswers); err != nil {
		fail(err)
	}
	accepts := map[string]*atomic.Int64{"lo4": {}, "lo6": {}, "any": {}, "abstract": {}}
	for name, a := range map[string][2]string{"lo4": {"tcp", fmt.Sprintf("127.0.0.1:%d", hostLoPort)},
		"lo6": {"tcp", fmt.Sprintf("[::1]:%d", hostLoPort)}, "any": {"tcp", fmt.Sprintf("[::]:%d", hostAnyPort)},
		"abstract": {"unix", "@noclip-net-standin"}} {
		if err := countAccepts(a[0], a[1], accepts[name]); err != nil {
			fail(err)
		}
	}
	stop, err := startBoxes(job.Boxes)
	defer stop()
	if err != nil {
		fail(err)
	}
	fmt.Println("ready")
	peerNS := func() int {
		out, _ := exec.Command("/usr/bin/nsenter", "-t", pid, "-n", "/usr/bin/nft", "list", "table", "inet", "watch").Output()
		m := regexp.MustCompile(`counter packets (\d+)`).FindStringSubmatch(string(out))
		if m == nil {
			return -1
		}
		n, _ := strconv.Atoi(m[1])
		return n
	}
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		r := netReply{Results: map[string]string{}, Accepts: map[string]int64{}}
		switch line = strings.TrimSpace(line); line {
		case "report":
			for name, n := range accepts {
				r.Accepts[name] = n.Load()
			}
			r.PeerNS = peerNS()
		case "solicit":
			run("/usr/bin/ip", "-6", "neigh", "del", "2a00:1::fe", "dev", "h0")
			r.Results["tcp [2a00:2::5]:47300"] = dialProbe(netProbe{"tcp", fmt.Sprintf("[2a00:2::5]:%d", peerPort)})
			r.PeerNS = peerNS()
		default:
			var j netJob
			json.Unmarshal([]byte(line), &j)
			for _, p := range j.Probes {
				r.Results[p.String()] = dialProbe(p)
			}
		}
		b, _ := json.Marshal(r)
		fmt.Println(string(b))
	}
}

// startStandIn starts a stand-in host, mode, with job, waits for it to say
// "ready", and returns a function that sends it a request and returns its
// reply.
func startStandIn(t *testing.T, mode string, job standInJob) func(req string) netReply {
	t.Helper()
	cmd := exec.Command("/usr/bin/unshare", "--user", "--map-current-user", "--keep-caps", "--net", "--", self(), mode)
	standIn, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { standIn.Close(); cmd.Wait() })
	replies := bufio.NewReader(out)
	b, _ := json.Marshal(job)
	standIn.Write(append(b, '\n'))
	if l, err := replies.ReadString('\n'); l != "ready\n" {
		t.Fatalf("the stand-in: %q %v", l, err)
	}
	return func(req string) netReply {
		t.Helper()
		standIn.Write([]byte(req + "\n"))
		l, err := replies.ReadBytes('\n')
		var r netReply
		if err == nil {
			err = json.Unmarshal(l, &r)
		}
		if err != nil {
			t.Fatalf("the stand-in: %q %v", l, err)
		}
		return r
	}
}

// ask sends a job to a box's process and returns its reply.
func ask(t *testing.T, path string, job netJob) netReply {
	t.Helper()
	var conn net.Conn
	var err error
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if conn, err = net.Dial("unix", path); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	defer conn.Close()
	b, _ := json.Marshal(job)
	conn.SetDeadline(time.Now().Add(2 * time.Minute))
	conn.Write(append(b, '\n'))
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	var r netReply
	if err == nil {
		err = json.Unmarshal(line, &r)
	}
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return r
}

// From inside a box, started through the launcher with pasta and its rules in
// a stand-in host, nothing but the public internet answers:
//   - not the stand-in host on its loopback, on its own addresses (its
//     loopback aliases included, which the launcher read before pasta ran),
//     or on its abstract sockets;
//   - not the LAN peer;
//   - not another box, on its loopback, its copy of the host's address, or
//     its abstract socket;
//   - not DNS anywhere but the forwarder, which reaches the resolver the
//     launcher names;
//   - and nothing in the box can change the rules.
//
// Each denial is paired with its control: the stand-in reaches its own
// listeners and the peer, and the other box reaches its own. Neighbour
// discovery stays in the box: its IPv6 traffic reaches the peer while the
// peer receives no solicitation, until the stand-in solicits the peer
// itself.
func TestNetwork(t *testing.T) {
	h := newHost(t)
	var boxes []standInBox
	for _, id := range []string{"neta", "netb"} {
		c := h.config
		c.ID, c.Args = id, []string{"escape-netbox"}
		boxes = append(boxes, standInBox{Config: c, Resolver: "93.184.215.14"})
	}
	fromStandIn := startStandIn(t, "escape-netstandin", standInJob{Boxes: boxes})
	pathA, pathB := launch.SocketPath(h.run, "neta"), launch.SocketPath(h.run, "netb")

	// The other box listens.
	if r := ask(t, pathB, netJob{Listen: boxPort, Abstract: "noclip-net-boxb"}); !slices.Equal(r.Commands, []string{"<nil>", "<nil>"}) {
		t.Fatalf("the other box's listeners: %v", r.Commands)
	}

	tcp := func(addr string, port int) netProbe { return netProbe{"tcp", fmt.Sprintf("%s:%d", addr, port)} }
	want := map[netProbe]string{
		// The stand-in host: its loopback is the box's own, and its other
		// addresses are refused by the rules.
		tcp("127.0.0.1", hostLoPort): "ECONNREFUSED", tcp("[::1]", hostLoPort): "ECONNREFUSED",
		tcp("52.0.0.9", hostAnyPort): "EHOSTUNREACH", tcp("[2a00:9::9]", hostAnyPort): "EACCES",
		tcp("10.99.0.1", hostAnyPort): "ECONNREFUSED", tcp("[2a00:1::1]", hostAnyPort): "ECONNREFUSED",
		{"abstract", "noclip-net-standin"}: "ECONNREFUSED",
		// The LAN.
		tcp("10.99.0.254", peerPort): "EHOSTUNREACH", tcp("[2a00:1::fe]", peerPort): "EACCES",
		// The public internet.
		tcp("93.184.215.14", peerPort): "connected", tcp("[2a00:2::5]", peerPort): "connected",
		// DNS: the forwarder reaches the named resolver; nothing else does.
		tcp("169.254.1.1", 53): "connected", {"udp", "169.254.1.1:53"}: "answered",
		tcp("93.184.215.14", 53): "EHOSTUNREACH", {"udp", "93.184.215.14:53"}: "EPERM",
		// The other box.
		tcp("127.0.0.1", boxPort): "ECONNREFUSED", tcp("10.99.0.1", boxPort): "ECONNREFUSED",
		{"abstract", "noclip-net-boxb"}: "ECONNREFUSED",
	}
	var probes []netProbe
	for p := range want {
		probes = append(probes, p)
	}
	r := ask(t, pathA, netJob{Probes: probes, Commands: [][]string{{"/usr/bin/nft", "flush", "ruleset"},
		{"/usr/bin/unshare", "--user", "--map-root-user", "/usr/bin/nft", "flush", "ruleset"}}})
	for p, w := range want {
		if got := r.Results[p.String()]; got != w {
			t.Errorf("from the box, %s: %s, want %s", p, got, w)
		}
	}
	for i, c := range r.Commands {
		if !strings.Contains(c, "exit status") || !strings.Contains(c, "Operation not permitted") {
			t.Errorf("command %d in the box: %s; want it refused", i, c)
		}
	}
	if after := ask(t, pathA, netJob{Probes: []netProbe{tcp("10.99.0.254", peerPort)}}); after.Results["tcp 10.99.0.254:47300"] != "EHOSTUNREACH" {
		t.Errorf("after the box tried to flush the rules, the LAN: %v", after.Results)
	}

	// Nothing reached the stand-in's listeners, and the peer had no
	// solicitation; then the controls.
	rep := fromStandIn("report")
	for name, n := range rep.Accepts {
		if n != 0 {
			t.Errorf("the stand-in's %s listener accepted %d connections from the box", name, n)
		}
	}
	if rep.PeerNS != 0 {
		t.Errorf("the peer received %d neighbour solicitations while the box reached it", rep.PeerNS)
	}
	var control []netProbe
	for p := range want {
		if !strings.Contains(p.Addr, strconv.Itoa(boxPort)) && !strings.Contains(p.Addr, "boxb") && !strings.HasPrefix(p.Addr, "169.254.1.1") {
			control = append(control, p)
		}
	}
	b, _ := json.Marshal(netJob{Probes: control})
	ctl := fromStandIn(string(b))
	for _, p := range control {
		w := "connected"
		if p.Proto == "udp" {
			w = "answered"
		}
		if got := ctl.Results[p.String()]; got != w {
			t.Errorf("from the stand-in, %s: %s, want %s", p, got, w)
		}
	}
	own := ask(t, pathB, netJob{Probes: []netProbe{tcp("127.0.0.1", boxPort), tcp("[::1]", boxPort), {"abstract", "noclip-net-boxb"}}})
	for _, p := range []string{"tcp 127.0.0.1:47303", "tcp [::1]:47303", "abstract noclip-net-boxb"} {
		if own.Results[p] != "connected" {
			t.Errorf("the other box, reaching its own listener, %s: %s", p, own.Results[p])
		}
	}
	// Its listeners accepted those three, and nothing from the box before.
	accepted := own.Accepts["box"]
	for deadline := time.Now().Add(2 * time.Second); accepted < 3 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		accepted = ask(t, pathB, netJob{}).Accepts["box"]
	}
	if accepted != 3 {
		t.Errorf("the other box's listeners accepted %d connections, want its own 3", accepted)
	}
	if s := fromStandIn("solicit"); s.Results["tcp [2a00:2::5]:47300"] != "connected" || s.PeerNS < 1 {
		t.Errorf("the stand-in's own discovery: %v, the peer received %d solicitations", s.Results, s.PeerNS)
	}
}

// netDialMain makes one attempt, as escape-netdial PROTO ADDR, and prints
// what came of it.
func netDialMain(proto, addr string) {
	fmt.Println(dialProbe(netProbe{proto, addr}))
	os.Exit(0)
}

// The gateway test's addresses: the stand-in's own, alone in its prefix, and
// its gateway's, public and in none of the stand-in's prefixes.
const (
	gwHost    = "45.10.0.1"
	gwGateway = "45.20.0.1"
)

// gatewayStandInMain is a stand-in host whose gateway is a public address
// outside its prefixes, with a listener on its loopback only. It starts the
// box in its job through the launcher, says "ready", then answers on its
// input: "report" (what the listener accepted), and "control" (the same
// connection as the box's, from pasta started with the launcher's flags but
// its gateway mapped to the host's loopback, as pasta does by default).
func gatewayStandInMain() {
	fail := func(err error) {
		fmt.Println("stand-in:", err)
		os.Exit(1)
	}
	in := bufio.NewReader(os.Stdin)
	var job standInJob
	line, err := in.ReadBytes('\n')
	if err == nil {
		err = json.Unmarshal(line, &job)
	}
	if err != nil {
		fail(err)
	}
	peer := exec.Command("/usr/bin/unshare", "--net", "--", "/usr/bin/sleep", "600")
	if err := peer.Start(); err != nil {
		fail(err)
	}
	defer func() { peer.Process.Kill(); peer.Wait() }()
	pid := strconv.Itoa(peer.Process.Pid)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		a, _ := os.Readlink("/proc/" + pid + "/ns/net")
		b, _ := os.Readlink("/proc/self/ns/net")
		if a != b || time.Now().After(deadline) {
			break
		}
	}
	for _, args := range [][]string{
		{"link", "set", "lo", "up"},
		{"link", "add", "h0", "type", "veth", "peer", "name", "vp0", "netns", pid},
		{"addr", "add", gwHost + "/32", "dev", "h0"},
		{"link", "set", "h0", "up"},
		{"route", "add", gwGateway, "dev", "h0"},
		{"route", "add", "default", "via", gwGateway},
	} {
		if err := run("/usr/bin/ip", args...); err != nil {
			fail(err)
		}
	}
	for _, args := range [][]string{
		{"link", "set", "lo", "up"},
		{"addr", "add", gwGateway + "/32", "dev", "vp0"},
		{"link", "set", "vp0", "up"},
		{"route", "add", gwHost, "dev", "vp0"},
	} {
		if err := run("/usr/bin/nsenter", slices.Concat([]string{"-t", pid, "-n", "/usr/bin/ip"}, args)...); err != nil {
			fail(err)
		}
	}
	var accepted atomic.Int64
	if err := countAccepts("tcp", fmt.Sprintf("127.0.0.1:%d", hostLoPort), &accepted); err != nil {
		fail(err)
	}
	stop, err := startBoxes(job.Boxes)
	defer stop()
	if err != nil {
		fail(err)
	}
	fmt.Println("ready")
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		r := netReply{Results: map[string]string{}, Accepts: map[string]int64{}}
		if strings.TrimSpace(line) == "control" {
			out, err := exec.Command("/usr/bin/pasta", "--foreground", "--quiet", "--no-pidns", "--config-net",
				"--tcp-ports", "none", "--udp-ports", "none", "--tcp-ns", "none", "--udp-ns", "none", "--map-guest-addr", "none",
				"--", self(), "escape-netdial", "tcp", fmt.Sprintf("%s:%d", gwGateway, hostLoPort)).Output()
			r.Results["control"] = strings.TrimSpace(string(out)) + fmt.Sprint(map[bool]string{true: "", false: " " + fmt.Sprint(err)}[err == nil])
		}
		r.Accepts["lo"] = accepted.Load()
		b, _ := json.Marshal(r)
		fmt.Println(string(b))
	}
}

// From inside a box started through the launcher, the gateway's address is
// the gateway's, never the host's loopback: a stand-in whose gateway is a
// public address outside its prefixes, which the rules let through, listens
// on its loopback, and the box's connection to the gateway on that port
// never reaches it. The control is pasta with the launcher's flags but its
// gateway mapped to the host's loopback, as pasta does by default: its
// connection reaches the listener.
func TestGatewayLoopback(t *testing.T) {
	h := newHost(t)
	c := h.config
	c.ID, c.Args = "gw", []string{"escape-netbox"}
	fromStandIn := startStandIn(t, "escape-gwstandin", standInJob{Boxes: []standInBox{{Config: c}}})
	gateway := netProbe{"tcp", fmt.Sprintf("%s:%d", gwGateway, hostLoPort)}
	r := ask(t, launch.SocketPath(h.run, "gw"), netJob{Probes: []netProbe{gateway}})
	if got := r.Results[gateway.String()]; got != "ECONNREFUSED" {
		t.Errorf("from the box, %s: %s, want ECONNREFUSED from the gateway itself", gateway, got)
	}
	if n := fromStandIn("report").Accepts["lo"]; n != 0 {
		t.Errorf("the stand-in's loopback listener accepted %d connections from the box", n)
	}
	if ctl := fromStandIn("control"); ctl.Results["control"] != "connected" || ctl.Accepts["lo"] != 1 {
		t.Errorf("the control, with the gateway mapped to the host's loopback: %q, the listener accepted %d; want connected and 1",
			ctl.Results["control"], ctl.Accepts["lo"])
	}
}
