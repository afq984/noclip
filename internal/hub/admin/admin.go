// Package admin provides same-uid administration over a private Unix socket.
package admin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"github.com/afq984/noclip/internal/hub/store"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

var ErrHeadless = errors.New("headless")

type Request struct {
	Method string            `json:"method"`
	Params map[string]string `json:"params,omitempty"`
}
type Response struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}
type Handler func(context.Context, Request) (any, error)
type Server struct {
	l    *net.UnixListener
	wg   sync.WaitGroup
	done chan struct{}
}

func Listen(path string, handler Handler) (*Server, error) {
	if e := store.PrivateDir(filepath.Dir(path)); e != nil {
		return nil, e
	}
	if i, e := os.Lstat(path); e == nil {
		if i.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("admin path is not a socket")
		}
		os.Remove(path)
	}
	addr := &net.UnixAddr{Name: path, Net: "unix"}
	l, e := net.ListenUnix("unix", addr)
	if e != nil {
		return nil, e
	}
	if e = os.Chmod(path, 0600); e != nil {
		l.Close()
		return nil, e
	}
	s := &Server{l: l, done: make(chan struct{})}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			c, e := l.AcceptUnix()
			if e != nil {
				return
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				defer c.Close()
				if !sameUID(c) {
					return
				}
				c.SetDeadline(time.Now().Add(10 * time.Second))
				reader := bufio.NewScanner(c)
				reader.Buffer(make([]byte, 1024), 64<<10)
				if !reader.Scan() {
					return
				}
				var r Request
				if json.Unmarshal(reader.Bytes(), &r) != nil {
					return
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				v, e := handler(ctx, r)
				out := Response{}
				if e != nil {
					out.Error = "admin operation failed: " + safeError(e)
				} else {
					out.Result, _ = json.Marshal(v)
				}
				json.NewEncoder(c).Encode(out)
			}()
		}
	}()
	return s, nil
}
func safeError(e error) string {
	switch e.Error() {
	case "not_found", "not_supported", "bad_request", "unknown command", "headless":
		return e.Error()
	}
	return "internal"
}
func sameUID(c *net.UnixConn) bool {
	raw, e := c.SyscallConn()
	if e != nil {
		return false
	}
	ok := false
	raw.Control(func(fd uintptr) {
		u, e := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		ok = e == nil && u.Uid == uint32(os.Getuid())
	})
	return ok
}
func (s *Server) Close() error { e := s.l.Close(); s.wg.Wait(); return e }
func Call(ctx context.Context, path string, r Request) (json.RawMessage, error) {
	d := net.Dialer{}
	conn, e := d.DialContext(ctx, "unix", path)
	if e != nil {
		return nil, errors.New("noclip serve is not running")
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if e = json.NewEncoder(conn).Encode(r); e != nil {
		return nil, e
	}
	var out Response
	if e = json.NewDecoder(conn).Decode(&out); e != nil {
		return nil, e
	}
	if out.Error == "admin operation failed: headless" {
		return nil, ErrHeadless
	}
	if out.Error != "" {
		return nil, errors.New(out.Error)
	}
	return out.Result, nil
}
