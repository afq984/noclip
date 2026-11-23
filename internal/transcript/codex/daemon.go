package codex

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// DaemonFD uses the live Unix peer to restrict the search to one daemon's
// open rollouts. A submitted TUI prompt must match exactly one candidate.
// The daemon exposes no mapping from its peer connection to a foreground thread.
func DaemonFD(ctx context.Context, home, proc string, pid int, prompt string) (path, key string) {
	codexHome, err := processCodexHome(home, proc, pid)
	if err != nil {
		return "", ""
	}
	daemon := daemonPeer(ctx, codexHome, proc, pid)
	if daemon == 0 {
		return "", ""
	}
	for _, source := range rolloutFDs(codexHome, proc, daemon) {
		latest, ok := lastPrompt(ctx, source)
		if !ok {
			return "", ""
		}
		if latest == prompt {
			if path != "" && path != source {
				return "", ""
			}
			path = source
		}
	}
	if path != "" {
		return path, "codex/" + RolloutID(filepath.Base(path))
	}
	return "", ""
}

// UsesDaemon identifies a Codex client independently of its rollout or prompt.
func UsesDaemon(ctx context.Context, home, proc string, pid int) (bool, error) {
	codexHome, err := processCodexHome(home, proc, pid)
	if err != nil {
		return false, err
	}
	return daemonPeer(ctx, codexHome, proc, pid) != 0, ctx.Err()
}

func processCodexHome(home, proc string, pid int) (string, error) {
	dir := filepath.Join(proc, strconv.Itoa(pid))
	file, err := os.Open(filepath.Join(dir, "environ"))
	if err != nil {
		return "", err
	}
	defer file.Close()
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit))
	if err != nil {
		return "", err
	}
	for entry := range bytes.SplitSeq(data, []byte{0}) {
		if value, ok := bytes.CutPrefix(entry, []byte("CODEX_HOME=")); ok && len(value) != 0 {
			if data[len(data)-1] != 0 && bytes.HasSuffix(data, entry) {
				break
			}
			path := string(value)
			if !filepath.IsAbs(path) {
				cwd, err := os.Readlink(filepath.Join(dir, "cwd"))
				if err != nil {
					return "", err
				}
				path = filepath.Join(cwd, path)
			}
			return filepath.Clean(path), nil
		}
	}
	if len(data) == limit {
		return "", fmt.Errorf("process environment exceeds inspection limit")
	}
	return filepath.Join(home, ".codex"), nil
}

func daemonPeer(ctx context.Context, codexHome, proc string, pid int) int {
	state := filepath.Join(codexHome, "app-server-daemon")
	client := processSockets(proc, pid)
	for _, name := range []string{"daemon.pid", "app-server.pid"} {
		file, err := os.Open(filepath.Join(state, name))
		if err != nil {
			continue
		}
		var daemon struct {
			PID int `json:"pid"`
		}
		err = json.NewDecoder(io.LimitReader(file, 8192)).Decode(&daemon)
		file.Close()
		if err != nil || daemon.PID <= 1 || daemon.PID == pid {
			continue
		}
		if unixPeer(ctx, client, processSockets(proc, daemon.PID)) {
			return daemon.PID
		}
	}
	return 0
}

func lastPrompt(ctx context.Context, path string) (string, bool) {
	r, err := jsonl.Open(path)
	if err != nil {
		return "", false
	}
	defer r.Close()
	if r.End != r.Size {
		return "", false
	}
	r.Max = 1 << 20
	for off := r.End; off > 0; {
		if ctx.Err() != nil || r.ReadBytes >= 16<<20 {
			return "", false
		}
		row, ok, err := r.Prev(off)
		if err != nil || !ok {
			return "", false
		}
		off = row.Off
		if row.TooLarge {
			return "", false
		}
		if !bytes.Contains(row.Data, []byte(`"user"`)) {
			continue
		}
		value, err := transcript.Decode(row.Data)
		if err != nil {
			return "", false
		}
		for _, event := range Parse(value, transcript.Context{Off: row.Off}) {
			if event.User != nil && event.User.Source == "prompt" {
				return strings.Join(strings.Fields(event.User.Text), " "), true
			}
		}
	}
	return "", true
}

func processSockets(proc string, pid int) map[uint32]bool {
	out := map[uint32]bool{}
	dir := filepath.Join(proc, strconv.Itoa(pid), "fd")
	entries, _ := os.ReadDir(dir)
	for _, fd := range entries {
		link, err := os.Readlink(filepath.Join(dir, fd.Name()))
		if err != nil || !strings.HasPrefix(link, "socket:[") || !strings.HasSuffix(link, "]") {
			continue
		}
		inode, err := strconv.ParseUint(link[len("socket:["):len(link)-1], 10, 32)
		if err == nil && inode != 0 {
			out[uint32(inode)] = true
		}
	}
	return out
}

// Query the kernel for each exact socket inode. An anonymous Unix client socket
// has no peer address in procfs, and many clients can share the listener path.
func unixPeer(ctx context.Context, client, server map[uint32]bool) bool {
	if len(client) == 0 || len(server) == 0 {
		return false
	}
	const (
		netlinkSockDiag  = 4
		sockDiagByFamily = 20
		showPeer         = 4
		peerAttr         = 2
	)
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, netlinkSockDiag)
	if err != nil {
		return false
	}
	defer syscall.Close(fd)
	timeout := syscall.Timeval{Usec: 25000}
	if syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &timeout) != nil {
		return false
	}
	const header = syscall.NLMSG_HDRLEN
	order := binary.NativeEndian
	var req [header + 24]byte
	order.PutUint32(req[:4], uint32(len(req)))
	order.PutUint16(req[4:6], sockDiagByFamily)
	order.PutUint16(req[6:8], syscall.NLM_F_REQUEST)
	req[header] = syscall.AF_UNIX
	order.PutUint32(req[header+4:], ^uint32(0))
	order.PutUint32(req[header+12:], showPeer)
	order.PutUint64(req[header+16:], ^uint64(0))
	var response [256]byte
	var seq uint32
	for inode := range client {
		if ctx.Err() != nil {
			return false
		}
		seq++
		order.PutUint32(req[8:12], seq)
		order.PutUint32(req[header+8:], inode)
		if syscall.Sendto(fd, req[:], 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}) != nil {
			return false
		}
		n, address, err := syscall.Recvfrom(fd, response[:], 0)
		if err != nil {
			return false
		}
		from, ok := address.(*syscall.SockaddrNetlink)
		if !ok || from.Pid != 0 {
			return false
		}
		messages, err := syscall.ParseNetlinkMessage(response[:n])
		if err != nil {
			return false
		}
		for _, msg := range messages {
			if msg.Header.Seq != seq || msg.Header.Type != sockDiagByFamily || len(msg.Data) < 16 || order.Uint32(msg.Data[4:8]) != inode {
				continue
			}
			for attrs := msg.Data[16:]; len(attrs) >= 4; {
				size := int(order.Uint16(attrs[:2]))
				if size < 4 || size > len(attrs) {
					break
				}
				if order.Uint16(attrs[2:4]) == peerAttr && size == 8 && server[order.Uint32(attrs[4:8])] {
					return true
				}
				aligned := (size + 3) &^ 3
				if aligned > len(attrs) {
					break
				}
				attrs = attrs[aligned:]
			}
		}
	}
	return false
}
