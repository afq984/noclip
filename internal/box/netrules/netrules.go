// Package netrules makes the rules that keep a box to the public internet:
// it reads every address the host has, and writes the nftables ruleset that a
// box's network namespace loads (docs/design/boxes.md, "The rules").
package netrules

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Forwarder is the box's resolver address. pasta answers DNS there and
// forwards it to the resolver the launcher is given.
var Forwarder = netip.MustParseAddr("169.254.1.1")

// public6 is the only IPv6 space a box may reach.
var public6 = netip.MustParsePrefix("2000::/3")

// special is refused to every box, whatever the host: each block in IANA's
// IPv4 special-purpose registry, and multicast; and the special-purpose IPv6
// blocks inside public6.
var special = mustPrefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.0.2.0/24", "192.31.196.0/24", "192.52.193.0/24", "192.88.99.0/24", "192.168.0.0/16",
	"192.175.48.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
	"2001::/23", "2001:db8::/32", "2002::/16", "2620:4f:8000::/48", "3fff::/20")

func mustPrefixes(s ...string) []netip.Prefix {
	ps := make([]netip.Prefix, len(s))
	for i, p := range s {
		ps[i] = netip.MustParsePrefix(p)
	}
	return ps
}

// ruleset is the box's table, for `nft -f`. Neighbour discovery comes before
// every reject and goes to any destination, since the gateway can lie in a
// host prefix. DNS passes only as TCP or UDP port 53 to the forwarder.
const ruleset = `table inet noclip {
  set blocked4 { type ipv4_addr; flags interval; auto-merge;
    elements = { %s } }
  set blocked6 { type ipv6_addr; flags interval; auto-merge;
    elements = { %s } }
  chain output {
    type filter hook output priority filter; policy drop;
    oifname "lo" accept
    icmpv6 type { nd-neighbor-solicit, nd-neighbor-advert, nd-router-solicit } ip6 hoplimit 255 accept
    ip daddr %s meta l4proto { tcp, udp } th dport 53 accept
    meta l4proto { tcp, udp } th dport 53 reject with icmpx admin-prohibited
    ip daddr @blocked4 reject with icmpx admin-prohibited
    ip6 daddr @blocked6 reject with icmpx admin-prohibited
    meta nfproto ipv4 accept
    ip6 daddr %s accept
    reject with icmpx admin-prohibited
  }
}
`

// Ruleset returns the nftables ruleset for a box whose host has the given
// prefixes, as HostPrefixes reads them. The box reaches the public internet,
// and DNS only through the forwarder; the special-purpose blocks and every
// host prefix are refused.
func Ruleset(host []netip.Prefix) (string, error) {
	var v4, v6 []string
	for _, p := range slices.Concat(special, host) {
		if !p.IsValid() || p.Addr().Is4In6() {
			return "", fmt.Errorf("prefix %v can't be a rule", p)
		}
		if p.Addr().Is4() {
			v4 = append(v4, p.Masked().String())
		} else {
			v6 = append(v6, p.Masked().String())
		}
	}
	return fmt.Sprintf(ruleset, strings.Join(v4, ", "), strings.Join(v6, ", "), Forwarder, public6), nil
}

// Refused reports whether the ruleset for host refuses a packet to a that
// leaves through the box's interface, apart from DNS to the forwarder and
// neighbour discovery. A destination the box holds itself goes through its
// loopback, which the ruleset accepts. The launcher uses Refused to refuse a
// resolver the box couldn't reach itself.
func Refused(a netip.Addr, host []netip.Prefix) bool {
	if !a.IsValid() {
		return true
	}
	// The kernel sends an IPv4-mapped destination as IPv4.
	a = a.Unmap().WithZone("")
	for _, p := range slices.Concat(special, host) {
		if p.Contains(a) {
			return true
		}
	}
	return a.Is6() && !public6.Contains(a)
}

// dumpSeq numbers HostPrefixes's request; every reply must carry it.
const dumpSeq = 1

// HostPrefixes returns every address on every interface in the process's
// network namespace, each as its network: loopback's included, and both ends
// of a point-to-point address. It reads them in one netlink dump, and refuses
// to return a partial list: it fails if the dump fails, is cut short, or the
// kernel marks it interrupted by a change.
func HostPrefixes() ([]netip.Prefix, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return nil, fmt.Errorf("the host's addresses: %w", err)
	}
	defer unix.Close(fd)
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, fmt.Errorf("the host's addresses: %w", err)
	}
	sa, err := unix.Getsockname(fd)
	self, ok := sa.(*unix.SockaddrNetlink)
	if err != nil || !ok {
		return nil, fmt.Errorf("the host's addresses: the netlink socket's address: %v", err)
	}
	// A header, then an ifaddrmsg for every family (AF_UNSPEC, all zero).
	req := make([]byte, unix.SizeofNlMsghdr+unix.SizeofIfAddrmsg)
	binary.NativeEndian.PutUint32(req[0:], uint32(len(req)))
	binary.NativeEndian.PutUint16(req[4:], unix.RTM_GETADDR)
	binary.NativeEndian.PutUint16(req[6:], unix.NLM_F_REQUEST|unix.NLM_F_DUMP)
	binary.NativeEndian.PutUint32(req[8:], dumpSeq)
	if err := unix.Sendto(fd, req, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, fmt.Errorf("the host's addresses: %w", err)
	}
	return readDump(func(b []byte) (int, bool, error) {
		n, _, flags, _, err := unix.Recvmsg(fd, b, nil, 0)
		return n, flags&unix.MSG_TRUNC != 0, err
	}, dumpSeq, self.Pid)
}

// The reasons HostPrefixes refuses a dump, besides an error the kernel
// reports in it.
var (
	errCut         = errors.New("a netlink reply was cut short")
	errInterrupted = errors.New("the addresses changed while they were read")
	errFiltered    = errors.New("the kernel filtered the dump")
	errFraming     = errors.New("a reply that isn't part of a multipart dump")
	errEnded       = errors.New("the dump ended before it was done")
	errOther       = errors.New("a netlink message from another request")
	errMalformed   = errors.New("a malformed netlink message")
)

// nlaTypeMask leaves a netlink attribute's type without its two flag bits.
const nlaTypeMask = ^uint16(unix.NLA_F_NESTED | unix.NLA_F_NET_BYTEORDER)

func align4(n int) int { return (n + 3) &^ 3 }

func refuse(err error) ([]netip.Prefix, error) {
	return nil, fmt.Errorf("the host's addresses: %w", err)
}

// readDump reads the replies to one RTM_GETADDR dump, through recv, which
// fills a buffer with one datagram and says whether it was cut short. It
// returns the prefixes sorted, without repeats, once the kernel ends the dump
// with a status of zero as the last message of its datagram. Every message is
// part of the multipart reply to this request, and none is filtered or
// marked interrupted.
func readDump(recv func([]byte) (int, bool, error), seq, pid uint32) ([]netip.Prefix, error) {
	buf := make([]byte, 1<<16)
	var out []netip.Prefix
	for {
		n, cut, err := recv(buf)
		switch {
		case err != nil:
			return refuse(err)
		case cut:
			return refuse(errCut)
		case n == 0:
			return refuse(errEnded)
		}
		for b := buf[:n]; len(b) > 0; {
			if len(b) < unix.SizeofNlMsghdr {
				return refuse(errMalformed)
			}
			size := int(binary.NativeEndian.Uint32(b[0:]))
			kind, flags := binary.NativeEndian.Uint16(b[4:]), binary.NativeEndian.Uint16(b[6:])
			if size < unix.SizeofNlMsghdr || size > len(b) {
				return refuse(errMalformed)
			}
			if binary.NativeEndian.Uint32(b[8:]) != seq || binary.NativeEndian.Uint32(b[12:]) != pid {
				return refuse(errOther)
			}
			switch {
			case flags&unix.NLM_F_DUMP_INTR != 0:
				return refuse(errInterrupted)
			case flags&unix.NLM_F_DUMP_FILTERED != 0:
				return refuse(errFiltered)
			case kind != unix.NLMSG_ERROR && flags&unix.NLM_F_MULTI == 0:
				return refuse(errFraming)
			}
			body := b[unix.SizeofNlMsghdr:size]
			b = b[min(align4(size), len(b)):]
			switch kind {
			case unix.NLMSG_DONE:
				// Without extended acknowledgements, the body is the dump's
				// status alone.
				if len(body) != 4 || len(b) != 0 {
					return refuse(errMalformed)
				}
				if status := int32(binary.NativeEndian.Uint32(body)); status != 0 {
					return refuse(syscall.Errno(-status))
				}
				slices.SortFunc(out, func(x, y netip.Prefix) int {
					if c := x.Addr().Compare(y.Addr()); c != 0 {
						return c
					}
					return x.Bits() - y.Bits()
				})
				return slices.Compact(out), nil
			case unix.NLMSG_ERROR:
				if len(body) < 4 || binary.NativeEndian.Uint32(body) == 0 {
					return refuse(errMalformed)
				}
				return refuse(syscall.Errno(-int32(binary.NativeEndian.Uint32(body))))
			case unix.RTM_NEWADDR:
				ps, err := addrPrefixes(body)
				if err != nil {
					return refuse(err)
				}
				out = append(out, ps...)
			default:
				return refuse(fmt.Errorf("%w: type %d", errMalformed, kind))
			}
		}
	}
}

// addrPrefixes reads one RTM_NEWADDR message: an ifaddrmsg, then its
// attributes. IFA_LOCAL is the interface's own address and IFA_ADDRESS the
// other end of a point-to-point link; elsewhere they match. The kernel always
// sends IFA_LOCAL for IPv4 and IFA_ADDRESS for IPv6, which sends IFA_LOCAL
// only for a point-to-point address. Each becomes its network, by the
// message's prefix length.
func addrPrefixes(body []byte) ([]netip.Prefix, error) {
	if len(body) < unix.SizeofIfAddrmsg {
		return nil, errMalformed
	}
	family, bits := body[0], int(body[1])
	var size int
	var required uint16
	switch family {
	case unix.AF_INET:
		size, required = 4, unix.IFA_LOCAL
	case unix.AF_INET6:
		size, required = 16, unix.IFA_ADDRESS
	default:
		// Not an IP address, so no packet from a box can reach it.
		return nil, nil
	}
	if bits > 8*size {
		return nil, errMalformed
	}
	var out []netip.Prefix
	found := false
	for a := body[align4(unix.SizeofIfAddrmsg):]; len(a) > 0; {
		if len(a) < 4 {
			return nil, errMalformed
		}
		n, kind := int(binary.NativeEndian.Uint16(a[0:])), binary.NativeEndian.Uint16(a[2:])
		if n < 4 || n > len(a) {
			return nil, errMalformed
		}
		if base := kind & nlaTypeMask; base == unix.IFA_ADDRESS || base == unix.IFA_LOCAL {
			// The kernel sets no flag on an address, so one with a flag
			// isn't an address this reader understands.
			addr, ok := netip.AddrFromSlice(a[4:n])
			if kind != base || !ok || n-4 != size {
				return nil, errMalformed
			}
			out = append(out, netip.PrefixFrom(addr, bits).Masked())
			found = found || kind == required
		}
		a = a[min(align4(n), len(a)):]
	}
	if !found {
		return nil, fmt.Errorf("%w: an address without its %s", errMalformed, map[uint16]string{unix.IFA_LOCAL: "IFA_LOCAL", unix.IFA_ADDRESS: "IFA_ADDRESS"}[required])
	}
	return out, nil
}
