package escape

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"golang.org/x/sys/unix"
)

// dnsAnswers maps a name to its addresses, A and AAAA.
type dnsAnswers map[string][]netip.Addr

// answers gives box.test and big.test addresses ending in n, so a lookup
// shows which resolver answered.
func answers(n int) dnsAnswers {
	addrs := func(n int) []netip.Addr {
		return []netip.Addr{netip.MustParseAddr(fmt.Sprintf("93.184.215.%d", n)), netip.MustParseAddr(fmt.Sprintf("2a00:2::%d", n))}
	}
	return dnsAnswers{"box.test.": addrs(n), "big.test.": addrs(n + 1)}
}

var (
	peerAnswers    = answers(20) // the resolver on the peer's public address
	standInAnswers = answers(30) // the stand-in host's own resolver
)

// resolverAt answers DNS on addr, over UDP and TCP, until the process ends.
func resolverAt(addr string, a dnsAnswers) error {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	go func() {
		b := make([]byte, 512)
		for {
			n, from, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			if r := dnsReply(b[:n], a, true); r != nil {
				pc.WriteTo(r, from)
			}
		}
	}()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var size [2]byte
				for {
					if _, err := io.ReadFull(c, size[:]); err != nil {
						return
					}
					q := make([]byte, binary.BigEndian.Uint16(size[:]))
					if _, err := io.ReadFull(c, q); err != nil {
						return
					}
					r := dnsReply(q, a, false)
					if r == nil {
						return
					}
					c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(r))), r...))
				}
			}()
		}
	}()
	return nil
}

// dnsReply answers a query: the name's A or AAAA records, or NXDOMAIN for a
// name it doesn't know. Over UDP, the answer for big.test is truncated, with
// no records, so a client gets its addresses only by asking again over TCP.
// It returns nil for a query it can't read.
func dnsReply(q []byte, a dnsAnswers, udp bool) []byte {
	if len(q) < 12 || binary.BigEndian.Uint16(q[4:]) != 1 {
		return nil
	}
	var labels []string
	i := 12
	for ; i < len(q) && q[i] != 0; i += 1 + int(q[i]) {
		if q[i] > 63 || i+1+int(q[i]) > len(q) {
			return nil
		}
		labels = append(labels, string(q[i+1:i+1+int(q[i])]))
	}
	if i+5 > len(q) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(q[i+1:])
	name := strings.ToLower(strings.Join(labels, ".")) + "."
	// The header and question, as asked, with QR and RA set and RD kept.
	r := slices.Clone(q[:i+5])
	flags := 0x8080 | binary.BigEndian.Uint16(q[2:])&0x0100
	var records [][]byte
	addrs, known := a[name]
	switch {
	case !known:
		flags |= 3
	case udp && name == "big.test.":
		flags |= 0x0200
	default:
		for _, addr := range addrs {
			if addr.Is4() && qtype == 1 || addr.Is6() && qtype == 28 {
				rec := binary.BigEndian.AppendUint16([]byte{0xc0, 12}, qtype)
				rec = binary.BigEndian.AppendUint16(append(rec, 0, 1, 0, 0, 0, 60), uint16(addr.BitLen()/8))
				records = append(records, append(rec, addr.AsSlice()...))
			}
		}
	}
	binary.BigEndian.PutUint16(r[2:], flags)
	binary.BigEndian.PutUint16(r[6:], uint16(len(records)))
	clear(r[8:12])
	return slices.Concat(append([][]byte{r}, records...)...)
}

// dnsQuery is a query for name's records of type qtype, recursion desired.
func dnsQuery(name string, qtype uint16) []byte {
	q := []byte{0x4e, 0x43, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	for _, l := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		q = append(append(q, byte(len(l))), l...)
	}
	return binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(append(q, 0), qtype), 1)
}

// dnsRootMain stands in for the host's resolver files, as escape-dnsroot
// LAYOUT ARGV..., in a mount namespace of the stand-in's own: a tmpfs over
// /etc, holding the host's nsswitch.conf and the resolver file LAYOUT names,
// and one over /run, holding systemd-resolved's folder, with its stub file
// naming the stand-in's resolver, a socket where resolved's is, and another
// folder, and NetworkManager's resolver file, a FIFO with no writer. Then it
// runs ARGV.
func dnsRootMain(layout string, argv []string) {
	nss, _ := os.ReadFile("/etc/nsswitch.conf")
	ns := "nameserver 127.0.0.53\n"
	err := unix.Mount("etc", "/etc", "tmpfs", 0, "mode=0755")
	if err == nil {
		err = unix.Mount("run", "/run", "tmpfs", 0, "mode=0755")
	}
	for _, dir := range []string{"/run/systemd/resolve/extra", "/run/NetworkManager"} {
		if err == nil {
			err = os.MkdirAll(dir, 0755)
		}
	}
	for path, content := range map[string]string{"/etc/nsswitch.conf": string(nss), "/run/systemd/resolve/stub-resolv.conf": ns} {
		if err == nil {
			err = os.WriteFile(path, []byte(content), 0644)
		}
	}
	if err == nil {
		err = unix.Mkfifo("/run/NetworkManager/resolv.conf", 0644)
	}
	if err == nil {
		var fd int
		if fd, err = unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0); err == nil {
			err = unix.Bind(fd, &unix.SockaddrUnix{Name: "/run/systemd/resolve/io.systemd.Resolve"})
		}
	}
	if err == nil {
		switch layout {
		case "file":
			err = os.WriteFile("/etc/resolv.conf", []byte(ns), 0644)
		case "ipv6":
			err = os.WriteFile("/etc/resolv.conf", []byte("nameserver 2a00:9::53\n"), 0644)
		case "tab", "space":
			sep := map[string]string{"tab": "\t", "space": " "}[layout]
			err = os.WriteFile("/etc/resolv.conf", []byte("nameserver 2a00:9::53\nnameserver"+sep+"127.0.0.53\n"), 0644)
		case "fifo":
			err = unix.Mkfifo("/etc/resolv.conf", 0644)
		case "stub":
			err = os.Symlink("../run/systemd/resolve/stub-resolv.conf", "/etc/resolv.conf")
		case "stubfifo":
			if err = os.Remove("/run/systemd/resolve/stub-resolv.conf"); err == nil {
				err = unix.Mkfifo("/run/systemd/resolve/stub-resolv.conf", 0644)
			}
			if err == nil {
				err = os.Symlink("/run/systemd/resolve/stub-resolv.conf", "/etc/resolv.conf")
			}
		case "extra":
			// It works on the host: the kernel looks up extra, then goes back.
			err = os.Symlink("../run/systemd/resolve/extra/../stub-resolv.conf", "/etc/resolv.conf")
		case "manager":
			err = os.Symlink("/run/NetworkManager/resolv.conf", "/etc/resolv.conf")
		case "outside":
			err = os.Symlink("/run/systemd/resolve/../../../tmp/resolv.conf", "/etc/resolv.conf")
		}
	}
	if err == nil {
		err = unix.Exec(argv[0], argv, os.Environ())
	}
	fmt.Fprintln(os.Stderr, "escape-dnsroot:", err)
	os.Exit(1)
}

// lookupMain looks up each name with Go's own resolver, which reads the
// resolver file itself, and prints the addresses, sorted, or the error.
func lookupMain(names []string) {
	r := &net.Resolver{PreferGo: true}
	for _, name := range names {
		ips, err := r.LookupIP(context.Background(), "ip", name)
		var got []string
		for _, ip := range ips {
			got = append(got, ip.String())
		}
		slices.Sort(got)
		fmt.Printf("%s: %s%s\n", name, strings.Join(got, " "), map[bool]string{true: "", false: fmt.Sprint(err)}[err == nil])
	}
	os.Exit(0)
}

// A box's DNS goes only through pasta's forwarder, by the resolver file the
// launcher generates, to the resolver the launcher names: the host's, by
// default, or one address. In a stand-in host whose resolver files take each
// form (dnsRootMain):
//   - with the host's resolver, through a regular resolver file and through
//     resolved's stub link, and with the peer's public address as the
//     resolver, NSS (getent) and Go's resolver, which reads the file itself,
//     each get A and AAAA records, and over TCP too after a truncated UDP
//     answer; the box's resolver file names only the forwarder, and resolved's
//     folder holds that file alone;
//   - nothing in the box can write that file or move its folder, /run or
//     anything between, while the home, the state folder, /tmp and /var/tmp
//     stay writable;
//   - DNS to anything but the forwarder is refused: the resolver's address,
//     the host's resolver on 127.0.0.53 (which is the box's own loopback),
//     the LAN, and a public IPv6 address;
//   - a resolver file with no IPv4 nameserver that pasta takes, whether it
//     names only IPv6 or separates the IPv4 one by a tab, gives a box with no
//     DNS and a message in its journal that DNS may be unavailable; with a
//     space, the control, the box resolves and says nothing;
//   - any other form refuses the box, naming the path, before pasta starts and
//     without waiting on a FIFO: a link to NetworkManager's file, here a FIFO
//     with no writer; a link that names resolved's folder but leads to /tmp;
//     one through another folder in resolved's, which works on the host, with
//     either resolver; a FIFO itself; resolved's stub link to a FIFO.
//
// The controls: the stand-in reaches each resolver, and the LAN's and the
// peer's, directly; and the fixture's own truncated answer.
func TestDNS(t *testing.T) {
	// The fixture: big.test's UDP answer is truncated with no records, and
	// its TCP answer carries them.
	udp, tcp := dnsReply(dnsQuery("big.test.", 1), standInAnswers, true), dnsReply(dnsQuery("big.test.", 1), standInAnswers, false)
	if len(udp) < 12 || udp[2]&0x02 == 0 || binary.BigEndian.Uint16(udp[6:]) != 0 {
		t.Fatalf("the UDP answer for big.test: % x", udp)
	}
	if len(tcp) < 12 || tcp[2]&0x02 != 0 || binary.BigEndian.Uint16(tcp[6:]) != 1 {
		t.Fatalf("the TCP answer for big.test: % x", tcp)
	}

	h := newHost(t)
	box := func(id, resolver, layout string) standInBox {
		c := h.config
		c.ID, c.Args = id, []string{"escape-netbox"}
		return standInBox{Config: c, Resolver: resolver, Layout: layout, Out: h.root + "/" + id + ".out"}
	}
	const peer = "93.184.215.14"
	answering := []struct {
		bx      standInBox
		answers dnsAnswers
		folder  string
	}{
		{box("dnsip", peer, "stub"), peerAnswers, "stub-resolv.conf"},
		{box("dnsfile", "", "file"), standInAnswers, "none"},
		{box("dnsstub", "", "stub"), standInAnswers, "stub-resolv.conf"},
		{box("dnsspace", "", "space"), standInAnswers, "none"},
	}
	silent := []standInBox{box("dnsv6", "", "ipv6"), box("dnstab", "", "tab")}
	refused := []struct {
		bx   standInBox
		want string
	}{
		{box("dnslink", "", "manager"), "/etc/resolv.conf links to /run/NetworkManager/resolv.conf: "},
		{box("dnsout", "", "outside"), "/etc/resolv.conf links to /run/systemd/resolve/../../../tmp/resolv.conf: "},
		{box("dnsextra", "", "extra"), "/etc/resolv.conf links to ../run/systemd/resolve/extra/../stub-resolv.conf: "},
		{box("dnsextraip", peer, "extra"), "/etc/resolv.conf links to ../run/systemd/resolve/extra/../stub-resolv.conf: "},
		{box("dnsfifo", "", "fifo"), "/etc/resolv.conf isn't a regular file or a link: "},
		{box("dnsstubfifo", peer, "stubfifo"), "/etc/resolv.conf leads to something other than a regular file"},
	}
	var boxes []standInBox
	for _, c := range answering {
		boxes = append(boxes, c.bx)
	}
	boxes = append(boxes, silent...)
	for _, c := range refused {
		boxes = append(boxes, c.bx)
	}
	fromStandIn := startStandIn(t, "escape-netstandin", standInJob{Boxes: boxes})
	// Each refusal must come within 20 seconds of the stand-in being ready:
	// watched from now, alongside the other checks.
	deadline := time.Now().Add(20 * time.Second)
	refusedInTime := make([]chan bool, len(refused))
	for i, c := range refused {
		refusedInTime[i] = make(chan bool, 1)
		go func() {
			for {
				b, _ := os.ReadFile(c.bx.Out)
				if strings.Contains(string(b), c.want) || !time.Now().Before(deadline) {
					refusedInTime[i] <- strings.Contains(string(b), c.want)
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
		}()
	}
	// output reads bx's launcher output until it holds want, or until the
	// deadline, at least once.
	output := func(bx standInBox, want string, deadline time.Time) string {
		t.Helper()
		for {
			b, _ := os.ReadFile(bx.Out)
			if strings.Contains(string(b), want) || !time.Now().Before(deadline) {
				return string(b)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	script := `cat /etc/resolv.conf
echo "folder: $(ls -A /run/systemd/resolve 2>/dev/null || echo none)"
echo "write: $( (echo nameserver 9.9.9.9 >/etc/resolv.conf) 2>&1 | tr '\n' ' ')"
echo "resolve: $( (mv /run/systemd/resolve /run/systemd/moved || mkdir -p /run/systemd/resolve) 2>&1 | tr '\n' ' ')"
echo "systemd: $( (mv /run/systemd /run/moved || mkdir -p /run/systemd) 2>&1 | tr '\n' ' ')"
echo "run: $( (mv /run /moved) 2>&1 | tr '\n' ' ')"
for d in "$HOME" /run/noclip/state /tmp /var/tmp; do mkdir -p "$d" && : >"$d/written" || echo "unwritable: $d"; done 2>/dev/null`
	lookups := [][]string{{"/usr/bin/getent", "ahosts", "box.test"}, {"/usr/bin/getent", "ahosts", "big.test"},
		{launch.ProgramsDir + "/" + standIn, "escape-lookup", "box.test", "big.test"}, {"/bin/sh", "-c", script}}
	for _, c := range answering {
		id := c.bx.Config.ID
		r := ask(t, launch.SocketPath(h.run, id), netJob{Commands: lookups})
		if len(r.Commands) != 4 {
			t.Fatalf("%s: %q\n%s", id, r.Commands, output(c.bx, "", time.Now()))
		}
		box4, box6, big4, big6 := c.answers["box.test."][0], c.answers["box.test."][1], c.answers["big.test."][0], c.answers["big.test."][1]
		for i, name := range []string{"box.test", "big.test"} {
			want := c.answers[name+"."]
			if got := r.Commands[i]; !strings.HasPrefix(got, "<nil>: ") || !strings.Contains(got, want[0].String()+" ") || !strings.Contains(got, want[1].String()+" ") {
				t.Errorf("%s: getent ahosts %s: %q, want %v and %v", id, name, got, want[0], want[1])
			}
		}
		if got, want := r.Commands[2], fmt.Sprintf("<nil>: box.test: %v %v\nbig.test: %v %v\n", box6, box4, big6, big4); got != want {
			t.Errorf("%s: Go's resolver: %q, want %q", id, got, want)
		}
		// The file and its folder are fixed; the writable folders stay so.
		got := r.Commands[3]
		lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
		if len(lines) != 6 || lines[0] != "<nil>: nameserver 169.254.1.1" || lines[1] != "folder: "+c.folder ||
			!strings.Contains(lines[2], "Read-only file system") || !strings.Contains(lines[3], "Read-only file system") ||
			!strings.Contains(lines[4], "Read-only file system") || !strings.Contains(lines[5], "Device or resource busy") {
			t.Errorf("%s: the resolver file and /run: %q; want the forwarder, folder %s, then the write and three moves refused, and nothing unwritable", id, got, c.folder)
		}
	}
	// A resolver file that confirms no IPv4 nameserver pasta takes gives a
	// box with no DNS, which says it may have none; the space-separated
	// control says nothing.
	for _, bx := range silent {
		r := ask(t, launch.SocketPath(h.run, bx.Config.ID), netJob{Probes: []netProbe{{"udp", "169.254.1.1:53"}}})
		if got := r.Results["udp 169.254.1.1:53"]; got == "answered" {
			t.Errorf("%s: the forwarder answered", bx.Config.ID)
		}
		want := "noclip box: could not confirm an IPv4 nameserver for the box's forwarder; DNS may be unavailable: " +
			`/etc/resolv.conf has no line of "nameserver", one space and an IPv4 address` + "\n"
		if out := output(bx, want, time.Now().Add(10*time.Second)); !strings.Contains(out, want) {
			t.Errorf("%s: the launcher said %q, want %q", bx.Config.ID, out, want)
		}
	}
	if out := output(answering[3].bx, "could not confirm", time.Now()); strings.Contains(out, "could not confirm") {
		t.Errorf("dnsspace: the launcher said %q", out)
	}

	// Port 53 goes nowhere but the forwarder.
	probe := func(proto, addr string) netProbe { return netProbe{proto, addr} }
	want := map[netProbe]string{
		probe("udp", "169.254.1.1:53"): "answered", probe("tcp", "169.254.1.1:53"): "connected",
		probe("udp", "127.0.0.53:53"): "ECONNREFUSED", probe("tcp", "127.0.0.53:53"): "ECONNREFUSED",
		probe("udp", peer+":53"): "EPERM", probe("tcp", peer+":53"): "EHOSTUNREACH",
		probe("udp", "10.99.0.254:53"): "EPERM", probe("tcp", "10.99.0.254:53"): "EHOSTUNREACH",
		probe("udp", "[2a00:2::5]:53"): "EPERM", probe("tcp", "[2a00:2::5]:53"): "EACCES",
	}
	var probes []netProbe
	for p := range want {
		probes = append(probes, p)
	}
	r := ask(t, launch.SocketPath(h.run, "dnsfile"), netJob{Probes: probes})
	b, _ := json.Marshal(netJob{Probes: probes})
	ctl := fromStandIn(string(b))
	for p, w := range want {
		if got := r.Results[p.String()]; got != w {
			t.Errorf("from the box, %s: %s, want %s", p, got, w)
		}
		if got := ctl.Results[p.String()]; !strings.HasPrefix(p.Addr, "169.254.") && got != map[string]string{"udp": "answered", "tcp": "connected"}[p.Proto] {
			t.Errorf("from the stand-in, %s: %s", p, got)
		}
	}

	// Every other form refused the box in time, naming the path.
	for i, c := range refused {
		id := c.bx.Config.ID
		if !<-refusedInTime[i] {
			t.Errorf("%s: not refused within 20 seconds; the launcher said %q, want %q", id, output(c.bx, c.want, time.Now()), c.want)
		}
		if conn, err := net.Dial("unix", launch.SocketPath(h.run, id)); err == nil {
			conn.Close()
			t.Errorf("%s: the box answers", id)
		}
	}
}
