// Package agentcli implements agent and hook entry points for noclip and coord.
package agentcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
)

type client struct {
	conn net.Conn
	scan *bufio.Scanner
	next uint64
	stop func() bool
}

func connect(ctx context.Context, kind string, timeout time.Duration) (*client, error) {
	return connectHello(ctx, kind, timeout, nil)
}

func connectHello(ctx context.Context, kind string, timeout time.Duration, out any) (*client, error) {
	return connectAs(ctx, agentwire.Hello{Client: kind, Version: 1}, timeout, out)
}

func connectAs(ctx context.Context, hello agentwire.Hello, timeout time.Duration, out any) (*client, error) {
	var conn net.Conn
	var err error
	for _, path := range agentwire.SocketCandidates() {
		conn, err = (&net.Dialer{Timeout: timeout}).DialContext(ctx, "unix", path)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.ECONNREFUSED) {
			break
		}
	}
	if err != nil {
		return nil, connectError(err, os.ReadFile)
	}

	c := &client{conn: conn, scan: bufio.NewScanner(conn)}
	c.scan.Buffer(make([]byte, 4096), agentwire.MaxFrame)
	c.stop = context.AfterFunc(ctx, func() { conn.Close() })
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	if err = c.call("hello", hello, out); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func connectError(err error, readFile func(string) ([]byte, error)) error {
	if errors.Is(err, syscall.ENOENT) && agySandboxInit(readFile) {
		return agentwire.AgySandboxRefusal()
	}
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		return agentwire.Refuse("sandbox_blocked")
	}
	return err
}

func agySandboxInit(readFile func(string) ([]byte, error)) bool {
	comm, err := readFile("/proc/1/comm")
	if err != nil || strings.TrimSpace(string(comm)) != "exe" {
		return false
	}
	args, err := readFile("/proc/1/cmdline")
	name, _, _ := strings.Cut(string(args), "\x00")
	return err == nil && agentwire.IsAgyName(filepath.Base(name))
}

// park transfers a completed handshake to the operation's longer deadline.
func (c *client) park(ctx context.Context) error {
	if !c.stop() {
		return net.ErrClosed
	}
	c.stop = context.AfterFunc(ctx, func() { c.conn.Close() })
	deadline, _ := ctx.Deadline()
	return c.conn.SetDeadline(deadline)
}

func (c *client) close() {
	c.stop()
	c.conn.Close()
}

func (c *client) request(op string, params any) error {
	c.next++
	if op == "ask.open" {
		// JSON escaping must not turn an input within the protocol budget into
		// an oversized socket frame.
		var raw bytes.Buffer
		encoder := json.NewEncoder(&raw)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(params); err != nil {
			return err
		}
		frame := json.NewEncoder(c.conn)
		frame.SetEscapeHTML(false)
		return frame.Encode(agentwire.Request{ID: c.next, Op: op, Params: raw.Bytes()})
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return json.NewEncoder(c.conn).Encode(agentwire.Request{ID: c.next, Op: op, Params: raw})
}

func (c *client) receive() (agentwire.Frame, error) {
	var frame agentwire.Frame
	if !c.scan.Scan() {
		if err := c.scan.Err(); err != nil {
			return frame, err
		}
		return frame, io.EOF
	}
	if err := json.Unmarshal(c.scan.Bytes(), &frame); err != nil {
		return frame, err
	}
	if frame.Err != nil {
		return frame, frame.Err
	}
	return frame, nil
}

func (c *client) call(op string, params, out any) error {
	if err := c.request(op, params); err != nil {
		return err
	}
	frame, err := c.receive()
	if err != nil {
		return err
	}
	if frame.ID != c.next || len(frame.OK) == 0 {
		return errors.New("invalid agent socket reply")
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(frame.OK, out)
}

func retryable(err error) bool {
	var refusal *agentwire.Refusal
	var network net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, io.ErrClosedPipe) || errors.As(err, &network) && network.Timeout() ||
		errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, io.EOF) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) ||
		errors.As(err, &refusal) && refusal.Code == "hub_unreachable"
}

func retry(ctx context.Context, wait bool, action func(context.Context) error) error {
	return retryWhen(ctx, wait, 250*time.Millisecond, 4*time.Second, retryable, action)
}

func retryWhen(ctx context.Context, wait bool, delay, maxDelay time.Duration, shouldRetry func(error) bool, action func(context.Context) error) error {
	deadline := time.Now().Add(30 * time.Second)
	if d, ok := ctx.Deadline(); ok && (wait || d.Before(deadline)) {
		deadline = d
	}
	for ; ; delay = min(maxDelay, delay*2) {
		attempt := ctx
		var cancel context.CancelFunc
		if !wait {
			attempt, cancel = context.WithDeadline(ctx, minDeadline(deadline, time.Now().Add(4*time.Second)))
		}
		err := action(attempt)
		if cancel != nil {
			cancel()
		}
		if !shouldRetry(err) {
			return err
		}
		pause := min(delay, time.Until(deadline))
		if pause <= 0 {
			return agentwire.Refuse("hub_unreachable")
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return agentwire.Refuse("hub_unreachable")
		case <-timer.C:
		}
	}
}

func minDeadline(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func call(ctx context.Context, wait bool, op string, params, out any) error {
	if op == "show" {
		deadline, stop := context.WithTimeout(ctx, 32*time.Second)
		defer stop()
		return retry(deadline, true, func(attempt context.Context) error {
			hello, cancel := context.WithTimeout(attempt, 2*time.Second)
			defer cancel()
			c, err := connect(hello, "cli", time.Second)
			if err != nil {
				return err
			}
			defer c.close()
			if err = c.park(attempt); err != nil {
				return err
			}
			return c.call(op, params, out)
		})
	}
	return retry(ctx, wait, func(ctx context.Context) error {
		c, err := connect(ctx, "cli", time.Second)
		if err != nil {
			return err
		}
		defer c.close()
		return c.call(op, params, out)
	})
}
