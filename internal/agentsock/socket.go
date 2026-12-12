// Package agentsock relays attributed Unix-socket requests to the hub.
package agentsock

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/redact"
)

type Server struct {
	LastText     func(context.Context, agentwire.Attribution, string, string) *agentwire.LastText
	SendPosition func(context.Context, agentwire.Attribution) *agentwire.LastText
	FindAskCall  FindAskCall
	client       herdrsock.Identity
	listenerMu   sync.Mutex
	listener     *net.UnixListener
	stopping     bool
	mu           sync.Mutex
	next         uint64
	conns        map[uint64]*peerConn
	agents       map[string]int
	pids         map[int]int
}

const (
	maxConnections        = 48
	maxAgentConnections   = 12
	maxProcessConnections = 8
	handshakeTimeout      = 2 * time.Second
	idleTimeout           = 10 * time.Second
)

type peerConn struct {
	beginUpload *agentwire.BlobPut
	uploads     map[string]*upload
	hello       bool
	chat        bool
	*net.UnixConn
	mu            sync.Mutex
	pending       uint64
	onHold        func()
	checkDecision func(context.Context) error
	term          string
}

func New(client herdrsock.Identity) *Server {
	return &Server{client: client, conns: make(map[uint64]*peerConn), agents: make(map[string]int), pids: make(map[int]int)}
}

func (s *Server) listen(ctx context.Context, path string) (*net.UnixListener, *os.File, error) {
	if !filepath.IsAbs(path) || len(path) >= 108 {
		return nil, nil, errors.New("invalid agent socket path")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, nil, err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, nil, errors.New("agent socket directory must be private (0700)")
	}
	lock, err := os.OpenFile(filepath.Join(dir, "agent.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, nil, err
	}
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			lock.Close()
			return nil, nil, err
		}
		select {
		case <-wait.Done():
			lock.Close()
			return nil, nil, wait.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	defer func() {
		if err != nil {
			lock.Close()
		}
	}()
	// Serialize binding and publication with process shutdown. Never hold
	// this mutex while waiting for another coordinator's flock.
	s.listenerMu.Lock()
	defer s.listenerMu.Unlock()
	if s.stopping {
		err = net.ErrClosed
		return nil, nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, nil, err
	}
	existing, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, nil, err
	case existing.Mode()&os.ModeSocket == 0:
		err = errors.New("agent socket path is occupied by a non-socket file")
		return nil, nil, err
	default:
		if err = os.Remove(path); err != nil {
			return nil, nil, err
		}
	}
	var listener *net.UnixListener
	listener, err = net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, nil, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, nil, err
	}
	s.listener = listener
	return listener, lock, nil
}

// CloseListener unlinks the owned listener synchronously and prevents another
// bind on this server. Its Serve call retains the flock until cleanup.
func (s *Server) CloseListener() {
	s.listenerMu.Lock()
	defer s.listenerMu.Unlock()
	s.stopping = true
	if s.listener != nil {
		s.listener.Close()
	}
}

func (s *Server) Serve(ctx context.Context, emit func(any) error) error {
	listener, lock, err := s.listen(ctx, agentwire.Socket())
	if err != nil {
		return err
	}
	defer lock.Close()
	defer func() {
		s.listenerMu.Lock()
		s.listener = nil
		s.listenerMu.Unlock()
	}()
	ctx, cancel := context.WithCancel(ctx)
	var peers sync.WaitGroup
	defer peers.Wait()
	defer cancel()
	defer listener.Close()
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	attribute := attribution{client: s.client}
	for {
		conn, err := acceptWithRetry(ctx, listener.AcceptUnix)
		if err != nil {
			return err
		}
		pid, fd, err := peerCredentials(conn)
		peer := &peerConn{UnixConn: conn}
		s.mu.Lock()
		if err != nil || len(s.conns) >= maxConnections || s.pids[pid] >= maxProcessConnections {
			s.mu.Unlock()
			conn.Close()
			if fd >= 0 {
				unix.Close(fd)
			}
			continue
		}
		s.pids[pid]++
		s.next++
		id := s.next
		s.conns[id] = peer
		s.mu.Unlock()
		peers.Add(1)
		go func() {
			defer peers.Done()
			defer func() {
				peer.Close()
				s.mu.Lock()
				delete(s.conns, id)
				s.pids[pid]--
				if s.pids[pid] == 0 {
					delete(s.pids, pid)
				}
				if peer.term != "" {
					s.agents[peer.term]--
					if s.agents[peer.term] == 0 {
						delete(s.agents, peer.term)
					}
				}
				s.mu.Unlock()
			}()
			s.peer(ctx, peer, id, pid, fd, &attribute, emit)
		}()
	}
}

func acceptWithRetry(ctx context.Context, accept func() (*net.UnixConn, error)) (*net.UnixConn, error) {
	for {
		conn, err := accept()
		if err == nil || ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
			return conn, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func peerCredentials(conn *net.UnixConn) (int, int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, -1, err
	}
	var cred *unix.Ucred
	var credErr error
	fd := -1
	err = raw.Control(func(n uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(n), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if credErr == nil && int(cred.Uid) == os.Getuid() {
			pin, e := unix.GetsockoptInt(int(n), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
			if e == nil {
				fd = pin
			} else if !errors.Is(e, unix.ENOPROTOOPT) && !errors.Is(e, unix.EINVAL) {
				credErr = e
			}
		}
	})
	if err != nil {
		return 0, fd, err
	}
	if credErr != nil {
		return 0, fd, credErr
	}
	if int(cred.Uid) != os.Getuid() {
		return 0, fd, errors.New("foreign agent socket peer")
	}
	return int(cred.Pid), fd, nil
}

func (s *Server) peer(parent context.Context, conn *peerConn, id uint64, pid, fd int, attribute *attribution, emit func(any) error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline := time.Now().Add(handshakeTimeout)
	conn.SetReadDeadline(deadline)
	if fd >= 0 {
		defer unix.Close(fd)
	}
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 4096), agentwire.MaxFrame+1)
	if !scanner.Scan() {
		return
	}
	first := true
	var who agentwire.Attribution
	forwarded := false
	var checked *checkedSend
	defer func() {
		if forwarded && parent.Err() == nil {
			_ = emit(agentwire.Event{Type: "closed", Conn: id})
		}
	}()
	for {
		var req agentwire.Request
		if len(scanner.Bytes()) > agentwire.MaxFrame || !utf8.Valid(scanner.Bytes()) || json.Unmarshal(scanner.Bytes(), &req) != nil || req.ID == 0 || req.Op == "" {
			return
		}
		if first {
			if req.Op != "hello" {
				return
			}
			probe, cancelProbe := context.WithDeadline(ctx, deadline)
			who = attribute.identify(probe, pid, func() bool {
				if fd < 0 {
					return false
				}
				n, e := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 0)
				return n != 0 || e != nil
			})
			cancelProbe()
			code := s.reserveAgent(conn, who)
			if code != "" {
				conn.SetWriteDeadline(time.Now().Add(time.Second))
				_ = json.NewEncoder(conn).Encode(agentwire.Frame{ID: req.ID, Err: agentwire.Refuse(code)})
				return
			}
			first = false
		} else if req.Op == "hello" {
			return
		}
		conn.mu.Lock()
		if conn.pending != 0 {
			conn.mu.Unlock()
			return
		}
		conn.pending = req.ID
		conn.hello = req.Op == "hello"
		chat := conn.chat
		if req.Op == "wait" || req.Op == "show" || req.Op == "doorbell.wait" || req.Op == "subscribe" || req.Op == "ask.open" {
			conn.SetReadDeadline(time.Time{})
		} else {
			conn.SetReadDeadline(time.Now().Add(idleTimeout))
		}
		conn.mu.Unlock()
		event := agentwire.Event{Type: "call", Conn: id, Who: who, Request: req}
		switch req.Op {
		case "filelinks.check":
			var failure *agentwire.Refusal
			if !chat {
				failure = agentwire.Refuse("chat_off")
			} else {
				checked, failure = checkFileLinks(req.Params)
			}
			_ = s.Reply(ctx, agentwire.Relay{Conn: id, Frame: agentwire.Frame{ID: req.ID, Err: failure, OK: []byte("{}")}})
			if !scanner.Scan() {
				return
			}
			continue
		case "send", "ask":
			var p agentwire.Send
			if json.Unmarshal(req.Params, &p) != nil {
				_ = s.Reply(ctx, agentwire.Relay{Conn: id, Frame: agentwire.Frame{ID: req.ID, Err: agentwire.Refuse("bad_request")}})
				if !scanner.Scan() {
					return
				}
				continue
			}
			key := agentwire.SendKey(p)
			if checked != nil && checked.cid == p.CID {
				shape := p
				shape.Attachments = nil
				if agentwire.SendKey(shape) == checked.shape {
					key = checked.key
					event.FileLinks = checked.links
				}
			}
			checked = nil
			event.ReqSHA = &key
			rawBytes := len(p.Body)
			event.BodyBytes = &rawBytes
			p.Body = redact.Text(p.Body)
			if p.Question != nil {
				for i := range p.Question.Options {
					p.Question.Options[i].Label = redact.Text(p.Question.Options[i].Label)
					p.Question.Options[i].Hint = redact.Text(p.Question.Options[i].Hint)
				}
			}
			event.Params, _ = json.Marshal(p)
			if chat && s.SendPosition != nil && (p.To == "owner" || p.ReplyTo != "" || p.Thread != "" || req.Op == "ask") {
				event.SendSlot = s.SendPosition(ctx, who)
			}
		case "ack":
			if chat && s.SendPosition != nil {
				event.ReadSlot = s.SendPosition(ctx, who)
			}
		case "blob.put", "blob.data":
			relay, err := s.chatUpload(conn, &event)
			if !relay {
				_ = s.Reply(ctx, agentwire.Relay{Conn: id, Frame: agentwire.Frame{ID: req.ID, Err: err, OK: []byte("{}")}})
				if !scanner.Scan() {
					return
				}
				continue
			}
		case "ask.open":
			var p agentwire.AskRequest
			if json.Unmarshal(req.Params, &p) != nil {
				return
			}
			exact, ok := exactAsk(who.Kind, p)
			if !ok {
				return
			}
			if !exact.Clipped && s.FindAskCall != nil {
				observation := s.FindAskCall(ctx, who, p, exact)
				exact.CallID = observation.CallID
				if observation.Watch != nil {
					conn.mu.Lock()
					conn.onHold = func() {
						conn.checkDecision = observation.CheckDecision
						go func() {
							wait, cancel := context.WithTimeout(parent, time.Hour)
							defer cancel()
							stop := context.AfterFunc(ctx, func() { time.AfterFunc(3*time.Second, cancel) })
							defer stop()
							if ended := observation.Watch(wait); ended != nil {
								raw, _ := json.Marshal(ended)
								if len(raw) < agentwire.MaxFrame-4096 {
									_ = emit(agentwire.Event{Type: "ask.result", Conn: id, Who: who, Request: agentwire.Request{Params: raw}})
								}
							}
						}()
					}
					conn.mu.Unlock()
				}
			}
			event.Params, _ = json.Marshal(exact)
			if len(event.Params) > agentwire.MaxFrame-4096 {
				exact = agentwire.AskOpen{Event: exact.Event, SessionID: exact.SessionID, InputSHA: exact.InputSHA, Clipped: true}
				event.Params, _ = json.Marshal(exact)
			}
		case "hook":
			var p agentwire.Hook
			if json.Unmarshal(req.Params, &p) != nil {
				return
			}
			if who.Kind == "agy" {
				p.Input = agentwire.HookInput{AgyHookInput: p.Input.AgyHookInput}
			} else {
				p.Input.AgyHookInput = agentwire.AgyHookInput{}
				switch p.Event {
				case "PostToolUse", "UserPromptSubmit":
					p.Input = agentwire.HookInput{SessionID: p.Input.SessionID, ToolName: p.Input.ToolName, InputSHA: p.Input.InputSHA}
				case "Stop":
					p.Input.LastAssistantMessage = redact.Text(p.Input.LastAssistantMessage)
				default:
					p.Input.LastAssistantMessage = ""
				}
			}
			if p.Event == "Stop" && chat && p.Input.LastAssistantMessage != "" && s.LastText != nil {
				p.LastText = s.LastText(ctx, who, p.Input.SessionID, p.Input.LastAssistantMessage)
			} else {
				p.LastText = nil
			}
			event.Params, _ = json.Marshal(p)
		}
		forwarded = true
		if emit(event) != nil || !scanner.Scan() {
			return
		}
	}
}

func (s *Server) reserveAgent(conn *peerConn, who agentwire.Attribution) string {
	if who.Daemon {
		return "codex_daemon"
	}
	if who.Term == "" {
		return "not_an_agent"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.agents[who.Term] >= maxAgentConnections {
		return "connection_limit"
	}
	conn.term = who.Term
	s.agents[who.Term]++
	return ""
}

func (s *Server) Reply(ctx context.Context, relay agentwire.Relay) error {
	s.mu.Lock()
	conn := s.conns[relay.Conn]
	s.mu.Unlock()
	if conn == nil {
		return net.ErrClosed
	}
	conn.mu.Lock()
	defer conn.mu.Unlock()
	if relay.ID != 0 && relay.ID != conn.pending {
		return errors.New("stale agent socket reply")
	}
	if relay.Push == "decide" && conn.checkDecision != nil {
		if err := conn.checkDecision(ctx); err != nil {
			return err
		}
	}
	if relay.Close {
		defer conn.Close()
	}
	if relay.ID == 0 && relay.Push == "" {
		return nil
	}
	frame, err := json.Marshal(relay.Frame)
	if err != nil {
		return err
	}
	if len(frame)+1 > agentwire.MaxFrame {
		conn.Close()
		return errors.New("agent socket response exceeds frame limit")
	}
	conn.SetWriteDeadline(time.Now().Add(time.Second))
	_, err = conn.Write(append(frame, '\n'))
	if err != nil {
		conn.Close()
		return err
	}
	if relay.ID != 0 {
		if conn.hello && relay.Err == nil {
			var identity agentwire.Identity
			conn.chat = json.Unmarshal(relay.OK, &identity) == nil && identity.Chat == "on"
		}
		conn.rememberUpload(relay.Frame)
		conn.pending = 0
		if relay.Hold {
			conn.SetReadDeadline(time.Time{})
			if conn.onHold != nil {
				conn.onHold()
			}
		} else {
			conn.SetReadDeadline(time.Now().Add(idleTimeout))
		}
		conn.onHold = nil
	}
	return nil
}
