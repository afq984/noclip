// Package transport multiplexes coordinator calls and streams over one process.
package transport

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/proto"
)

var ErrIncompatible = errors.New("incompatible coordinator platform or protocol")

// IncompatibleHello wraps a coordinator's incompatible_protocol answer to
// hello in ErrIncompatible and returns other errors unchanged.
func IncompatibleHello(err error) error {
	var api *proto.Error
	if errors.As(err, &api) && api.Code == "incompatible_protocol" {
		return fmt.Errorf("%w: %v", ErrIncompatible, err)
	}
	return err
}

var ErrDisconnected = errors.New("coordinator disconnected")
var ErrSlowConsumer = errors.New("stream consumer exceeded 128 queued frames")

type Config struct {
	Prefix   []string // e.g. ssh -F config alias; default ssh Target
	Target   string
	Binary   string            // single-binary compatibility override
	Binaries map[string]string // linux/amd64 and linux/arm64; selected using target uname
	Args     []string
	Stderr   io.Writer
}
type Bootstrap struct {
	Uploaded bool
	Platform string
	Hash     string
	Duration time.Duration
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
func command(ctx context.Context, cfg Config, script string) *exec.Cmd {
	prefix := cfg.Prefix
	if len(prefix) == 0 {
		if cfg.Target == "local" {
			prefix = []string{"/bin/sh", "-c"}
		} else {
			prefix = []string{"ssh", cfg.Target}
		}
	}
	args := append(append([]string{}, prefix[1:]...), script)
	cmd := exec.CommandContext(ctx, prefix[0], args...)
	cmd.Stderr = cfg.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	return cmd
}
func shell(script string) string { return "sh -c " + quote(script) }

const maxStartupOutput = 64 << 10

func markStartup(marker, script string) string {
	return "printf '%s\\n' " + quote(marker) + "; " + script
}

func discardStartup(out *bufio.Reader, marker, target string) error {
	line := marker + "\n"
	matched := 0
	for read := 1; ; read++ {
		b, err := out.ReadByte()
		if err != nil {
			return fmt.Errorf("machine %q: missing coordinator startup marker: %w", target, err)
		}
		switch {
		case b == line[matched]:
			matched++
			if matched == len(line) {
				return nil
			}
		case b == line[0]:
			// The opening '~' occurs only once in a marker.
			matched = 1
		default:
			matched = 0
		}
		if read-matched > maxStartupOutput {
			return fmt.Errorf("machine %q: login shell printed more than 64 KiB before coordinator startup", target)
		}
	}
}

func probeOutput(ctx context.Context, cfg Config, marker, script string) ([]byte, error) {
	cmd := command(ctx, cfg, shell(markStartup(marker, script)))
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(out)
	if err := discardStartup(reader, marker, cfg.Target); err != nil {
		if errors.Is(err, io.EOF) {
			if waitErr := cmd.Wait(); waitErr != nil {
				return nil, waitErr
			}
		} else {
			_ = cmd.Cancel()
			_ = cmd.Wait()
		}
		return nil, err
	}
	body, err := io.ReadAll(reader)
	waitErr := cmd.Wait()
	if err != nil {
		return nil, err
	}
	return body, waitErr
}

// Connect checks platform/cache, uploads atomically only on a miss, then execs the
// cached coordinator. Each operation uses exactly the configured command prefix.
func Connect(ctx context.Context, cfg Config) (*Client, Bootstrap, error) {
	start := time.Now()
	if cfg.Stderr != nil {
		cfg.Stderr = &stderrWriter{dst: cfg.Stderr}
	}
	var b Bootstrap
	marker := "~noclip-" + rand.Text()
	selectedArch := ""
	if len(cfg.Binaries) > 0 {
		out, err := probeOutput(ctx, cfg, marker, "uname -sm")
		if err != nil {
			return nil, b, fmt.Errorf("bootstrap architecture: %w", err)
		}
		platform := strings.TrimSpace(string(out))
		var errSelect error
		cfg.Binary, selectedArch, errSelect = selectBinary(platform, cfg.Binaries)
		if errSelect != nil {
			return nil, b, errSelect
		}
	}
	f, err := os.Open(cfg.Binary)
	if err != nil {
		return nil, b, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return nil, b, err
	}
	b.Hash = hex.EncodeToString(h.Sum(nil))
	cache := "\"$HOME/.cache/noclip/coord-" + b.Hash + "\""
	probe := "set -eu; uname -sm; if [ -x " + cache + " ]; then echo hit; else echo miss; fi"
	out, err := probeOutput(ctx, cfg, marker, probe)
	if err != nil {
		return nil, b, fmt.Errorf("bootstrap probe: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		return nil, b, fmt.Errorf("unexpected bootstrap response %q", out)
	}
	b.Platform = lines[0]
	if b.Platform != "Linux x86_64" && b.Platform != "Linux aarch64" {
		return nil, b, fmt.Errorf("unsupported platform %q", b.Platform)
	}
	if lines[1] == "miss" {
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return nil, b, err
		}
		script := "set -eu; umask 077; mkdir -p \"$HOME/.cache/noclip\"; tmp=$(mktemp \"$HOME/.cache/noclip/.coord-XXXXXXXX\"); trap 'rm -f \"$tmp\"' EXIT HUP INT TERM; cat > \"$tmp\"; chmod 700 \"$tmp\"; mv -f \"$tmp\" " + cache
		upload := command(ctx, cfg, shell(script))
		upload.Stdin = f
		if err = upload.Run(); err != nil {
			return nil, b, fmt.Errorf("bootstrap upload: %w", err)
		}
		b.Uploaded = true
	} else if lines[1] != "hit" {
		return nil, b, fmt.Errorf("unexpected cache status %q", lines[1])
	}
	script := "exec " + cache + " --stdio"
	for _, arg := range cfg.Args {
		script += " " + quote(arg)
	}
	cmd := command(ctx, cfg, shell(markStartup(marker, script)))
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, b, err
	}
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, b, err
	}
	cmd.Cancel = func() error {
		err := in.Close()
		if errors.Is(err, os.ErrClosed) {
			return nil
		}
		return err
	}
	cmd.WaitDelay = 12 * time.Second
	if err = cmd.Start(); err != nil {
		in.Close()
		outPipe.Close()
		return nil, b, err
	}
	reader := bufio.NewReader(outPipe)
	if err := discardStartup(reader, marker, cfg.Target); err != nil {
		in.Close()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		return nil, b, err
	}

	c := &Client{cmd: cmd, in: in, pending: make(map[string]*Stream), done: make(chan struct{})}
	c.writer.Encoder = json.NewEncoder(in)
	go c.read(reader, outPipe)
	// A hello barrier measures a usable channel and detects startup failure.
	var hello coordapi.Hello
	if err = c.Call(ctx, "hello", map[string]any{"protocols": []int{proto.Version}}, &hello); err != nil {
		c.Close()
		return nil, b, IncompatibleHello(err)
	}
	if hello.BuildID != b.Hash || hello.Protocol != proto.Version || (selectedArch != "" && hello.Arch != selectedArch) {
		c.Close()
		return nil, b, fmt.Errorf("%w: identity/protocol/architecture mismatch", ErrIncompatible)
	}
	b.Duration = time.Since(start)
	return c, b, nil
}

type Client struct {
	cmd       *exec.Cmd
	in        io.WriteCloser
	writer    proto.Writer
	mu        sync.Mutex
	pending   map[string]*Stream
	next      atomic.Uint64
	done      chan struct{}
	err       error
	closeOnce sync.Once
}
type Stream struct {
	ID     string
	frames chan proto.Frame
	done   chan struct{}
	mu     sync.Mutex
	err    error
	client *Client
	once   sync.Once
}

func (s *Stream) finish(err error) {
	s.once.Do(func() { s.mu.Lock(); s.err = err; s.mu.Unlock(); close(s.done) })
}
func (s *Stream) Recv(ctx context.Context) (proto.Frame, error) {
	select {
	case f := <-s.frames:
		return f, nil
	default:
	}
	select {
	case f := <-s.frames:
		return f, nil
	case <-s.done:
		select {
		case f := <-s.frames:
			return f, nil
		default:
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.err != nil {
			return proto.Frame{}, s.err
		}
		return proto.Frame{}, io.EOF
	case <-ctx.Done():
		return proto.Frame{}, ctx.Err()
	}
}
func (c *Client) Open(ctx context.Context, method string, params any) (*Stream, error) {
	id := fmt.Sprint(c.next.Add(1))
	s := &Stream{ID: id, frames: make(chan proto.Frame, 128), done: make(chan struct{}), client: c}
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return nil, err
	}
	c.pending[id] = s
	c.mu.Unlock()
	err := c.writer.Send(proto.Request{ID: id, Method: method, Params: proto.JSON(params)})
	if err != nil {
		c.remove(id, fmt.Errorf("%w: %v", ErrDisconnected, err))
		return nil, fmt.Errorf("%w: %v", ErrDisconnected, err)
	}
	go func() {
		select {
		case <-ctx.Done():
			s.Cancel()
		case <-s.done:
		}
	}()
	return s, nil
}
func (c *Client) remove(id string, err error) {
	c.mu.Lock()
	s := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if s != nil {
		s.finish(err)
	}
}
func (s *Stream) Cancel() {
	s.client.remove(s.ID, context.Canceled)
	// Best-effort cancellation is serialized with all other writes; no reply waiter.
	s.client.writer.Send(proto.Request{ID: fmt.Sprint(s.client.next.Add(1)), Method: "cancel", Params: proto.JSON(map[string]string{"id": s.ID})})
}
func (c *Client) Call(ctx context.Context, method string, params any, result any) error {
	s, err := c.Open(ctx, method, params)
	if err != nil {
		return err
	}
	f, err := s.Recv(ctx)
	if err != nil && ctx.Err() != nil {
		// Open owns cancellation. Removing the stream here could wake its
		// watcher on done before it sends the remote cancellation.
		return err
	}
	defer c.remove(s.ID, nil)
	if err != nil {
		return err
	}
	if f.Error != nil {
		return f.Error
	}
	if result != nil {
		return json.Unmarshal(f.Result, result)
	}
	return nil
}
func (c *Client) read(reader io.Reader, out io.Closer) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), proto.MaxFrame)
	var readErr error
	for scanner.Scan() {
		var f proto.Frame
		if err := json.Unmarshal(scanner.Bytes(), &f); err != nil {
			readErr = err
			break
		}
		id := f.ID
		if f.Stream != "" {
			id = f.Stream
		}
		c.mu.Lock()
		s := c.pending[id]
		c.mu.Unlock()
		if s == nil {
			continue
		}
		select {
		case s.frames <- f:
		default:
			c.remove(id, ErrSlowConsumer)
			go s.Cancel()
			continue
		}
		if f.ID != "" || f.Done {
			c.remove(id, nil)
		}
	}
	if scanner.Err() != nil {
		readErr = scanner.Err()
	}
	// If framing fails, terminate before Wait; otherwise wait for the child exit so
	// stdout data is fully drained before publishing the disconnect.
	if readErr != nil {
		c.killGroup()
	}
	out.Close()
	waitErr := c.cmd.Wait()
	if readErr == nil {
		readErr = waitErr
	}
	c.mu.Lock()
	c.err = ErrDisconnected
	if readErr != nil {
		c.err = fmt.Errorf("%w: %v", ErrDisconnected, readErr)
	}
	for id, s := range c.pending {
		s.finish(c.err)
		delete(c.pending, id)
	}
	close(c.done)
	c.mu.Unlock()
}
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.in.Close()
		timer := time.NewTimer(12 * time.Second)
		defer timer.Stop()
		select {
		case <-c.done:
		case <-timer.C:
			c.killGroup()
		}
	})
	<-c.done
	return nil
}

// Kill simulates a lost ssh channel; all pending callers receive ErrDisconnected.
func (c *Client) Kill() error { return c.killGroup() }
func (c *Client) killGroup() error {
	select {
	case <-c.done:
		return os.ErrProcessDone
	default:
	}
	return syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
}

func selectBinary(platform string, binaries map[string]string) (string, string, error) {
	arch := ""
	switch platform {
	case "Linux x86_64":
		arch = "linux/amd64"
	case "Linux aarch64":
		arch = "linux/arm64"
	default:
		return "", "", fmt.Errorf("%w: unsupported platform %q", ErrIncompatible, platform)
	}
	path := binaries[arch]
	if path == "" {
		return "", "", fmt.Errorf("missing coordinator for %s", arch)
	}
	return path, arch, nil
}
