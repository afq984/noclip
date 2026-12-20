package netrules

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

// nlmsg builds one netlink message, padded to four bytes.
func nlmsg(kind, flags uint16, seq, pid uint32, body []byte) []byte {
	b := make([]byte, unix.SizeofNlMsghdr)
	binary.NativeEndian.PutUint32(b[0:], uint32(len(b)+len(body)))
	binary.NativeEndian.PutUint16(b[4:], kind)
	binary.NativeEndian.PutUint16(b[6:], flags)
	binary.NativeEndian.PutUint32(b[8:], seq)
	binary.NativeEndian.PutUint32(b[12:], pid)
	return pad(append(b, body...))
}

func pad(b []byte) []byte {
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

// rta builds one route attribute.
func rta(kind uint16, data []byte) []byte {
	b := make([]byte, 4)
	binary.NativeEndian.PutUint16(b[0:], uint16(4+len(data)))
	binary.NativeEndian.PutUint16(b[2:], kind)
	return pad(append(b, data...))
}

// ifaddr builds an RTM_NEWADDR body: an ifaddrmsg, then attrs.
func ifaddr(family, bits byte, attrs ...[]byte) []byte {
	return slices.Concat(append([]byte{family, bits, 0, 0}, 1, 0, 0, 0), slices.Concat(attrs...))
}

func ip(s string) []byte { return netip.MustParseAddr(s).AsSlice() }

const pid = 4242

func newaddr(body []byte) []byte {
	return nlmsg(unix.RTM_NEWADDR, unix.NLM_F_MULTI, dumpSeq, pid, body)
}

// status is a reply's status field: 0, or an error number negated.
func status(n int32) []byte { return binary.NativeEndian.AppendUint32(nil, uint32(n)) }

func done(n int32) []byte { return nlmsg(unix.NLMSG_DONE, unix.NLM_F_MULTI, dumpSeq, pid, status(n)) }

// errReply is an NLMSG_ERROR reply: its status, then the request's header.
func errReply(n int32) []byte {
	return nlmsg(unix.NLMSG_ERROR, 0, dumpSeq, pid, slices.Concat(status(n), make([]byte, unix.SizeofNlMsghdr)))
}

// datagram is one reply as recv returns it.
type datagram struct {
	b   []byte
	cut bool
}

// errNoMore is what replay returns once its datagrams are used up, as a
// socket that never sends the end of the dump would leave a reader waiting.
var errNoMore = errors.New("no more replies")

// replay is a recv that returns datagrams in turn, then errNoMore.
func replay(ds ...datagram) func([]byte) (int, bool, error) {
	return func(buf []byte) (int, bool, error) {
		if len(ds) == 0 {
			return 0, false, errNoMore
		}
		d := ds[0]
		ds = ds[1:]
		return copy(buf, d.b), d.cut, nil
	}
}

var (
	lan     = ifaddr(unix.AF_INET, 24, rta(unix.IFA_ADDRESS, ip("10.20.30.20")), rta(unix.IFA_LOCAL, ip("10.20.30.20")))
	lan6    = ifaddr(unix.AF_INET6, 64, rta(unix.IFA_ADDRESS, ip("2a00:1::1")))
	ptp     = ifaddr(unix.AF_INET, 32, rta(unix.IFA_ADDRESS, ip("45.2.0.2")), rta(unix.IFA_LOCAL, ip("45.1.0.1")))
	ptp6    = ifaddr(unix.AF_INET6, 128, rta(unix.IFA_ADDRESS, ip("2a00:6::2")), rta(unix.IFA_LOCAL, ip("2a00:5::1")))
	loAlias = ifaddr(unix.AF_INET, 32, rta(unix.IFA_ADDRESS, ip("52.0.0.9")), rta(unix.IFA_LOCAL, ip("52.0.0.9")))
)

// The reader returns every prefix of a complete dump, both ends of a
// point-to-point address included, and refuses, for its own reason, every
// dump it can't show is whole.
func TestReadDump(t *testing.T) {
	ok := func(ds ...datagram) []datagram { return ds }
	one := func(msgs ...[]byte) []datagram { return []datagram{{b: slices.Concat(msgs...)}} }
	flagged := unix.IFA_LOCAL | unix.NLA_F_NET_BYTEORDER
	for _, c := range []struct {
		name string
		ds   []datagram
		want []string // when err is nil
		err  error
	}{
		{name: "one datagram", ds: one(newaddr(lan), newaddr(lan6), newaddr(loAlias), done(0)),
			want: []string{"10.20.30.0/24", "52.0.0.9/32", "2a00:1::/64"}},
		{name: "point-to-point: both ends", ds: one(newaddr(ptp), newaddr(ptp6), done(0)),
			want: []string{"45.1.0.1/32", "45.2.0.2/32", "2a00:5::1/128", "2a00:6::2/128"}},
		{name: "an attribute between the ends", ds: one(newaddr(ifaddr(unix.AF_INET, 32, rta(unix.IFA_ADDRESS, ip("45.2.0.2")),
			rta(unix.IFA_LABEL, []byte("h1\x00")), rta(unix.IFA_LOCAL, ip("45.1.0.1")))), done(0)),
			want: []string{"45.1.0.1/32", "45.2.0.2/32"}},
		{name: "over two datagrams, repeats once", ds: ok(datagram{b: newaddr(lan)}, datagram{b: slices.Concat(newaddr(lan), done(0))}),
			want: []string{"10.20.30.0/24"}},
		{name: "a family other than IP", ds: one(newaddr(ifaddr(45, 8, rta(1, []byte{9}))), newaddr(lan), done(0)),
			want: []string{"10.20.30.0/24"}},
		{name: "no addresses at all", ds: one(done(0)), want: []string{}},

		{name: "cut short", ds: ok(datagram{b: slices.Concat(newaddr(lan), done(0)), cut: true}), err: errCut},
		{name: "interrupted on an address", ds: one(nlmsg(unix.RTM_NEWADDR, unix.NLM_F_MULTI|unix.NLM_F_DUMP_INTR, dumpSeq, pid, lan), done(0)), err: errInterrupted},
		{name: "interrupted on done", ds: one(newaddr(lan), nlmsg(unix.NLMSG_DONE, unix.NLM_F_MULTI|unix.NLM_F_DUMP_INTR, dumpSeq, pid, status(0))), err: errInterrupted},
		{name: "filtered on an address", ds: one(nlmsg(unix.RTM_NEWADDR, unix.NLM_F_MULTI|unix.NLM_F_DUMP_FILTERED, dumpSeq, pid, lan), done(0)), err: errFiltered},
		{name: "filtered on done", ds: one(newaddr(lan), nlmsg(unix.NLMSG_DONE, unix.NLM_F_MULTI|unix.NLM_F_DUMP_FILTERED, dumpSeq, pid, status(0))), err: errFiltered},
		{name: "an address outside a multipart reply", ds: one(nlmsg(unix.RTM_NEWADDR, 0, dumpSeq, pid, lan), done(0)), err: errFraming},
		{name: "done outside a multipart reply", ds: one(newaddr(lan), nlmsg(unix.NLMSG_DONE, 0, dumpSeq, pid, status(0))), err: errFraming},
		{name: "never done", ds: one(newaddr(lan)), err: errNoMore},
		{name: "an empty datagram", ds: ok(datagram{b: newaddr(lan)}, datagram{}), err: errEnded},
		{name: "an error after an address, then done", ds: ok(datagram{b: slices.Concat(newaddr(lan), errReply(-int32(unix.EBUSY)))}, datagram{b: done(0)}), err: unix.EBUSY},
		{name: "an acknowledgement", ds: one(newaddr(lan), errReply(0), done(0)), err: errMalformed},
		{name: "done with an error", ds: one(newaddr(lan), done(-int32(unix.EINTR))), err: unix.EINTR},
		{name: "done with no status", ds: one(newaddr(lan), nlmsg(unix.NLMSG_DONE, unix.NLM_F_MULTI, dumpSeq, pid, nil)), err: errMalformed},
		{name: "done with one byte of status", ds: one(newaddr(lan), nlmsg(unix.NLMSG_DONE, unix.NLM_F_MULTI, dumpSeq, pid, status(-int32(unix.EINTR))[:1])), err: errMalformed},
		{name: "done with two bytes of status", ds: one(newaddr(lan), nlmsg(unix.NLMSG_DONE, unix.NLM_F_MULTI, dumpSeq, pid, status(-int32(unix.EINTR))[:2])), err: errMalformed},
		{name: "done with three bytes of status", ds: one(newaddr(lan), nlmsg(unix.NLMSG_DONE, unix.NLM_F_MULTI, dumpSeq, pid, status(-int32(unix.EINTR))[:3])), err: errMalformed},
		{name: "done with more than its status", ds: one(newaddr(lan), nlmsg(unix.NLMSG_DONE, unix.NLM_F_MULTI, dumpSeq, pid, slices.Concat(status(0), status(0)))), err: errMalformed},
		{name: "an address after done", ds: one(newaddr(lan), done(0), newaddr(lan6)), err: errMalformed},
		{name: "an error after done", ds: one(newaddr(lan), done(0), errReply(-int32(unix.EBUSY))), err: errMalformed},
		{name: "bytes after done", ds: one(newaddr(lan), done(0), []byte{0xff, 0xff, 0xff, 0xff}), err: errMalformed},
		{name: "another sequence", ds: one(nlmsg(unix.RTM_NEWADDR, unix.NLM_F_MULTI, dumpSeq+1, pid, lan), done(0)), err: errOther},
		{name: "another socket", ds: one(nlmsg(unix.RTM_NEWADDR, unix.NLM_F_MULTI, dumpSeq, pid+1, lan), done(0)), err: errOther},
		{name: "another message type", ds: one(nlmsg(unix.RTM_NEWLINK, unix.NLM_F_MULTI, dumpSeq, pid, lan), done(0)), err: errMalformed},
		{name: "a message longer than its datagram", ds: ok(datagram{b: newaddr(lan)[:20]}), err: errMalformed},
		{name: "a short header", ds: ok(datagram{b: make([]byte, 8)}), err: errMalformed},
		{name: "an attribute longer than its message, after a valid one", ds: one(newaddr(slices.Concat(ifaddr(unix.AF_INET, 24, rta(unix.IFA_LOCAL, ip("10.0.0.1"))),
			binary.NativeEndian.AppendUint16(binary.NativeEndian.AppendUint16(nil, 8), unix.IFA_ADDRESS))), done(0)), err: errMalformed},
		{name: "an IPv4 address of 16 bytes", ds: one(newaddr(ifaddr(unix.AF_INET, 24, rta(unix.IFA_LOCAL, ip("2a00::1")))), done(0)), err: errMalformed},
		{name: "a prefix too long", ds: one(newaddr(ifaddr(unix.AF_INET, 33, rta(unix.IFA_LOCAL, ip("10.0.0.1")))), done(0)), err: errMalformed},
		{name: "no address", ds: one(newaddr(ifaddr(unix.AF_INET, 24, rta(unix.IFA_LABEL, []byte("eth0\x00")))), done(0)), err: errMalformed},
		{name: "a flagged local end", ds: one(newaddr(ifaddr(unix.AF_INET, 32, rta(unix.IFA_ADDRESS, ip("45.2.0.2")), rta(uint16(flagged), ip("45.1.0.1")))), done(0)), err: errMalformed},
		{name: "a flagged peer end", ds: one(newaddr(ifaddr(unix.AF_INET, 32, rta(unix.IFA_ADDRESS|unix.NLA_F_NET_BYTEORDER, ip("45.2.0.2")), rta(unix.IFA_LOCAL, ip("45.1.0.1")))), done(0)), err: errMalformed},
		{name: "a nested peer end beside a valid local end", ds: one(newaddr(ifaddr(unix.AF_INET, 32, rta(unix.IFA_ADDRESS|unix.NLA_F_NESTED, ip("45.2.0.2")), rta(unix.IFA_LOCAL, ip("45.1.0.1")))), done(0)), err: errMalformed},
		{name: "a nested IPv6 local end beside a valid peer end", ds: one(newaddr(ifaddr(unix.AF_INET6, 128, rta(unix.IFA_ADDRESS, ip("2a00:6::2")), rta(unix.IFA_LOCAL|unix.NLA_F_NESTED, ip("2a00:5::1")))), done(0)), err: errMalformed},
		{name: "a flagged one-byte local end", ds: one(newaddr(ifaddr(unix.AF_INET, 32, rta(unix.IFA_ADDRESS, ip("45.2.0.2")), rta(uint16(flagged), []byte{1}))), done(0)), err: errMalformed},
		{name: "IPv4 without IFA_LOCAL", ds: one(newaddr(ifaddr(unix.AF_INET, 32, rta(unix.IFA_ADDRESS, ip("45.2.0.2")))), done(0)), err: errMalformed},
		{name: "IPv6 without IFA_ADDRESS", ds: one(newaddr(ifaddr(unix.AF_INET6, 128, rta(unix.IFA_LOCAL, ip("2a00:5::1")))), done(0)), err: errMalformed},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := readDump(replay(c.ds...), dumpSeq, pid)
			if c.err != nil {
				if !errors.Is(err, c.err) || got != nil {
					t.Fatalf("got %v, %v; want no prefixes and %v", got, err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s := []string{}
			for _, p := range got {
				s = append(s, p.String())
			}
			if !slices.Equal(s, c.want) {
				t.Errorf("got %v, want %v", s, c.want)
			}
		})
	}
}

// designBlocks is the design note's list of refused blocks
// (docs/design/boxes.md, "The rules"), typed here apart from the package's
// own, so that a block dropped from the package fails a test.
var designBlocks = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.0.2.0/24", "192.31.196.0/24", "192.52.193.0/24", "192.88.99.0/24", "192.168.0.0/16",
	"192.175.48.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
	"2001::/23", "2001:db8::/32", "2002::/16", "2620:4f:8000::/48", "3fff::/20",
}

// designRefused is the design's verdict on a destination, from designBlocks
// and the host's prefixes.
func designRefused(a netip.Addr, host []netip.Prefix) bool {
	a = a.Unmap().WithZone("")
	for _, s := range designBlocks {
		if netip.MustParsePrefix(s).Contains(a) {
			return true
		}
	}
	for _, p := range host {
		if p.Contains(a) {
			return true
		}
	}
	return a.Is6() && !netip.MustParsePrefix("2000::/3").Contains(a)
}

// last is the last address in p.
func last(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

// edges lists, for each of the design's blocks and 2000::/3, its first and
// last address and the addresses just outside it.
func edges() []netip.Addr {
	var out []netip.Addr
	for _, s := range append(slices.Clone(designBlocks), "2000::/3") {
		p := netip.MustParsePrefix(s)
		first, end := p.Addr(), last(p)
		for _, a := range []netip.Addr{first.Prev(), first, end, end.Next()} {
			if a.IsValid() {
				out = append(out, a)
			}
		}
	}
	return out
}

// The package refuses exactly the design's blocks, edges included.
func TestRefused(t *testing.T) {
	var got []string
	for _, p := range special {
		got = append(got, p.String())
	}
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(designBlocks))) {
		t.Errorf("the refused blocks are %v, want the design's %v", got, designBlocks)
	}
	for _, a := range edges() {
		if got, want := Refused(a, nil), designRefused(a, nil); got != want {
			t.Errorf("Refused(%v) = %v, want %v", a, got, want)
		}
	}
	host := []netip.Prefix{netip.MustParsePrefix("45.0.0.0/24"), netip.MustParsePrefix("2a00:1::/64")}
	for a, want := range map[string]bool{
		"1.1.1.1": false, "45.0.1.1": false, "2606:4700::1111": false, "::ffff:1.1.1.1": false,
		"45.0.0.9": true, "2a00:1::9": true, "fe80::1%eth0": true, "::ffff:10.0.0.1": true, "64:ff9b::101:101": true,
		"ff02::1": true, "::1": true, "255.255.255.255": true,
	} {
		if got := Refused(netip.MustParseAddr(a), host); got != want {
			t.Errorf("Refused(%s) = %v", a, got)
		}
	}
	if !Refused(netip.Addr{}, nil) {
		t.Error("an invalid address isn't refused")
	}
}

// Ruleset refuses a prefix it can't write as a rule. TestStandIn checks the
// rules it writes.
func TestRulesetInvalid(t *testing.T) {
	for _, bad := range []netip.Prefix{{}, netip.MustParsePrefix("::ffff:10.0.0.0/104")} {
		if _, err := Ruleset([]netip.Prefix{bad}); err == nil {
			t.Errorf("Ruleset accepted %v", bad)
		}
	}
}
