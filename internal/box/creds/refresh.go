package creds

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
)

// Refresh copies available logins on request. Supply a fresh, dedicated box
// connection with a deadline and close it afterwards. A box can stall a write
// (for example, with a FIFO). A failed copy may leave a partial file.
func Refresh(hostHome string, conn net.Conn) ([]string, error) {
	var h wire.Hello
	if wire.Read(conn, &h) != nil || h.Version != wire.Version || h.Instance == "" || wire.Write(conn, h) != nil {
		return nil, errors.New("box handshake failed")
	}
	return copyLogins(hostHome, func(path string, src *os.File) error {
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
	// Only fixed relative paths from paths appear in the command.
	script := `umask 077; cd "${HOME:?}" && mkdir -p ` + filepath.Dir(path) + " && cat > " + path
	r, err := request(conn, wire.Request{Op: "start", Args: []string{"/bin/sh", "-c", script}})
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
