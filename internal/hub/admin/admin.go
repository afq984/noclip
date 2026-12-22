// Package admin provides same-uid administration over a private Unix socket.
package admin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
	"net"
	"os"
	"path/filepath"
	"strings"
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
	case "not_found", "not_supported", "bad_request", "unknown command", "headless", "manager_required", "other_machine", "self", "unknown_manager", "cycle":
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

// AgentsRequest parses the agents subcommand, including flags after the target.
func AgentsRequest(args []string) (Request, error) {
	bad := errors.New("usage: noclip agents manage <pane-or-terminal> --by <pane-or-terminal> [--machine <m>] or noclip agents unmanage <pane-or-terminal> [--machine <m>]")
	if len(args) < 3 || args[0] != "agents" || (args[1] != "manage" && args[1] != "unmanage") {
		return Request{}, bad
	}
	r := Request{Method: "agents." + args[1], Params: map[string]string{"machine": "local"}}
	for i := 2; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") {
			name, value, has := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
			if name != "machine" && name != "by" || name == "by" && args[1] == "unmanage" {
				return Request{}, bad
			}
			if !has {
				i++
				if i >= len(args) {
					return Request{}, bad
				}
				value = args[i]
			}
			if value == "" || strings.HasPrefix(value, "-") {
				return Request{}, bad
			}
			r.Params[name] = value
		} else {
			if r.Params["target"] != "" {
				return Request{}, bad
			}
			r.Params["target"] = arg
		}
	}
	if r.Params["target"] == "" || args[1] == "manage" && r.Params["by"] == "" {
		return Request{}, bad
	}
	return r, nil
}

// Agents handles explicit marks using the same registry path as the app.
func Agents(ctx context.Context, registry *state.Registry, r Request) (any, error) {
	if r.Method != "agents.manage" && r.Method != "agents.unmanage" {
		return nil, errors.New("unknown command")
	}
	m := r.Params["machine"]
	if m == "" {
		m = "local"
	}
	if strings.HasPrefix(m, "box:") { // a box's agent has no pane to manage
		return nil, errors.New("not_supported")
	}
	ref, err := registry.Resolve(m, r.Params["target"])
	if err != nil {
		return nil, err
	}
	var by *hub.AgentRef
	if target := r.Params["by"]; target != "" {
		resolved, err := registry.Resolve(m, target)
		if err != nil {
			if err.Error() == "not_found" {
				return nil, errors.New("unknown_manager")
			}
			return nil, err
		}
		by = &resolved
	}
	managed := r.Method == "agents.manage"
	if err := registry.Manage(ctx, ref, managed, by); err != nil {
		return nil, err
	}
	return struct {
		hub.AgentRef
		Managed bool          `json:"managed"`
		By      *hub.AgentRef `json:"by,omitempty"`
	}{ref, managed, by}, nil
}
