package creds

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
)

// defaultRefreshTimeout bounds Refresh when the context has no deadline.
var defaultRefreshTimeout = 30 * time.Second

// Refresh copies available logins on request. ctx must be non-nil. It sets
// the connection deadline to the earlier of the context's deadline and
// defaultRefreshTimeout, for the whole exchange, and leaves that deadline
// set on conn when it returns (net.Conn offers no way to read back a
// caller's previous deadline, so a caller that reuses conn must set its
// own deadline again). Cancelling ctx also expires the connection
// deadline immediately. Supply a fresh, dedicated box connection and
// close it afterwards. A box can stall a write (for example, with a FIFO).
//
// A copy that fails before its rename leaves the previous login
// untouched: the child writes a temporary file and renames it onto the
// target only after checking its size. But an error after the login was
// sent means the outcome is unknown: a lost reply, or the deadline
// expiring after the rename, leaves it unclear whether the target was
// replaced, and files copied earlier in the same call may already have
// been replaced. Refresh never retries automatically.
func Refresh(ctx context.Context, hostHome string, conn net.Conn, enabled []Harness) ([]string, error) {
	deadline := time.Now().Add(defaultRefreshTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, errors.New("box connection failed")
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()
	var h wire.Hello
	if wire.Read(conn, &h) != nil || h.Version != wire.Version || h.Instance == "" || wire.Write(conn, h) != nil {
		return nil, errors.New("box handshake failed")
	}
	return copyLogins(hostHome, enabled, func(path string, src *os.File) error {
		if src == nil {
			return nil
		}
		// Leave space for the JSON envelope around one base64 input.
		const limit = (wire.MaxRequest - 128) / 4 * 3
		data, err := io.ReadAll(io.LimitReader(src, limit+1))
		if err != nil {
			return err
		}
		if len(data) > limit {
			return wire.ErrSize
		}
		return refresh(conn, path, data)
	})
}

// The box controls all reply fields. Never return its diagnostics or raw
// transport or decoding errors, which could contain the login.
func request(conn net.Conn, q wire.Request) (wire.Reply, error) {
	var r wire.Reply
	if wire.Write(conn, q) != nil || wire.Read(conn, &r) != nil {
		return wire.Reply{}, errors.New("box connection failed during " + q.Op)
	}
	return r, nil
}

func refresh(conn net.Conn, path string, data []byte) error {
	// Only fixed relative paths from logins appear in the command. The
	// login bytes go only through the child's input, never in arguments;
	// the expected byte count is passed as $1.
	dir := filepath.Dir(path)
	script := "umask 077; cd \"${HOME:?}\" || exit 1; " +
		"mkdir -p " + dir + " || exit 1; " +
		"tmp=$(mktemp " + dir + "/.noclip.XXXXXX) || exit 1; " +
		"trap 'rm -f \"$tmp\"' EXIT; " +
		"cat > \"$tmp\" || exit 1; " +
		"size=$(wc -c < \"$tmp\" | tr -d '[:space:]') || exit 1; " +
		"[ \"$size\" = \"$1\" ] || exit 1; " +
		// A FIFO or other non-regular destination must not be replaced
		// by a rename either. A link, broken or not, is replaced itself:
		// mv -fT treats the destination as a file, so a link to a
		// directory is replaced rather than moved into.
		"if [ -e " + path + " ] && [ ! -f " + path + " ] && [ ! -L " + path + " ]; then exit 1; fi; " +
		"chmod 0600 \"$tmp\" || exit 1; " +
		"mv -fT -- \"$tmp\" " + path + " || exit 1; " +
		"trap - EXIT; exit 0"
	r, err := request(conn, wire.Request{Op: "start", Args: []string{"/bin/sh", "-c", script, "sh", strconv.Itoa(len(data))}})
	if err != nil {
		return err
	}
	if r.Error != "" || r.Process <= 0 {
		return errors.New("box could not start copy")
	}
	p := r.Process
	w, err := request(conn, wire.Request{Op: "write", Process: p, ID: 1, Data: data})
	if err != nil {
		return err
	}
	c, err := request(conn, wire.Request{Op: "close", Process: p})
	if err != nil {
		return err
	}
	if c.Error != "" {
		return errors.New("box could not close input")
	}
	for {
		// list returns process numbers in order, strictly after the cursor.
		r, err := request(conn, wire.Request{Op: "list", After: p - 1})
		if err != nil {
			return err
		}
		if r.Error != "" || len(r.Processes) == 0 || r.Processes[0].Number != p {
			return errors.New("box lost copy process")
		}
		child := r.Processes[0]
		if child.Exit == nil && !child.ExitUnknown {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		f, err := request(conn, wire.Request{Op: "forget", Process: p})
		if err != nil {
			return err
		}
		if w.Error != "" || w.Outcome != "written" || child.ExitUnknown || *child.Exit != 0 {
			return errors.New("copy in box failed")
		}
		if f.Error != "" {
			return errors.New("box could not forget copy process")
		}
		return nil
	}
}
