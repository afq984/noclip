// coord is a channel-scoped, stateless coordinator. Stdout is protocol only.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/afq984/noclip/internal/agentcli"
	"github.com/afq984/noclip/internal/agentsock"
	"github.com/afq984/noclip/internal/agentswatch"
	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/coordapi"
	inputsend "github.com/afq984/noclip/internal/input"
	"github.com/afq984/noclip/internal/redact"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

type server struct {
	screenChecks chan coordapi.AgentScreenCheck
	files        fileCache
	fileReads    fileReadPool
	agentSocket  *agentsock.Server
	debug        bool
	transcripts  *conv.Resolver
	client       herdrsock.Client
	writer       proto.Writer
	build        string
	mu           sync.Mutex
	active       map[string]context.CancelFunc
	wg           sync.WaitGroup
	summaryCache conv.SummaryCache
}

func main() {
	if agentcli.Handles(os.Args[1:]) {
		signal.Ignore(syscall.SIGPIPE)
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		code := agentcli.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
		cancel()
		os.Exit(code)
	}
	signal.Ignore(syscall.SIGPIPE, syscall.SIGHUP)
	debug := flag.Bool("debug", false, "enable unredacted debug methods")
	stdio := flag.Bool("stdio", false, "serve newline JSON on stdin/stdout")
	session := flag.String("herdr-session", "", "named herdr session")
	socket := flag.String("herdr-socket", "", "explicit socket override")
	flag.Parse()
	if *debug && flag.NArg() == 3 && flag.Arg(0) == "transcript" && flag.Arg(1) == "tail" {
		out, err := (conv.Service{Path: flag.Arg(2), Key: "debug"}).Tail(conv.Budget{})
		if err != nil {
			fatal(err)
		}
		if err = json.NewEncoder(os.Stdout).Encode(out); err != nil {
			fatal(err)
		}
		return
	}
	if !*stdio {
		fmt.Fprintln(os.Stderr, "coord requires --stdio")
		os.Exit(2)
	}
	if strings.ContainsAny(*session, "/\\") || *session == "." || *session == ".." {
		fmt.Fprintln(os.Stderr, "invalid session name")
		os.Exit(2)
	}
	path := herdrsock.SocketPath(*session)
	if *socket != "" {
		path = *socket
	}
	exe, err := os.Executable()
	if err != nil {
		fatal(err)
	}
	f, err := os.Open(exe)
	if err != nil {
		fatal(err)
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	f.Close()
	if err != nil {
		fatal(err)
	}
	s := &server{debug: *debug, client: herdrsock.Client{Socket: path}, writer: proto.Writer{Encoder: json.NewEncoder(os.Stdout)}, build: hex.EncodeToString(h.Sum(nil)), active: make(map[string]context.CancelFunc), screenChecks: make(chan coordapi.AgentScreenCheck, 64)}
	s.agentSocket = agentsock.New(s.client.Identity())
	s.agentSocket.LastText = s.lastText
	s.agentSocket.SendPosition = s.sendPosition
	s.agentSocket.FindAskCall = s.findAskCall
	if err := s.serveStdio(); err != nil {
		fatal(err)
	}
}

func (s *server) serveStdio() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	stopShutdown := context.AfterFunc(ctx, func() {
		// Request contexts close the listening socket. Bound shutdown even
		// if closing the inherited stdin cannot interrupt a blocked read.
		time.AfterFunc(900*time.Millisecond, func() { os.Exit(1) })
		_ = os.Stdin.Close()
	})
	defer stopShutdown()
	err := s.serve(ctx, os.Stdin)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func fatal(err error) { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
func agentBoot() string {
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(boot))
}
func wireError(err error) *proto.Error {
	var e *proto.Error
	if errors.As(err, &e) {
		return e
	}
	return &proto.Error{Code: "coordinator", Message: err.Error()}
}
func (s *server) serve(ctx context.Context, in io.Reader) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if s.agentSocket != nil {
		s.wg.Go(func() { s.files.sweep(ctx) })
	}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), proto.MaxFrame)
	for scanner.Scan() {
		if ctx.Err() != nil {
			break
		}
		var req proto.Request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil || req.ID == "" || req.Method == "" {
			s.writer.Send(proto.Frame{ID: req.ID, Error: &proto.Error{Code: "invalid_request", Message: "expected id, method, params"}})
			continue
		}
		s.mu.Lock()
		if _, ok := s.active[req.ID]; ok {
			s.mu.Unlock()
			s.writer.Send(proto.Frame{ID: req.ID, Error: &proto.Error{Code: "duplicate_id", Message: "request id already active"}})
			continue
		}
		reqCtx, stop := context.WithCancel(ctx)
		s.active[req.ID] = stop
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer stop()
			defer func() { s.mu.Lock(); delete(s.active, req.ID); s.mu.Unlock() }()
			s.handle(reqCtx, req)
		}()
	}
	cancel()
	s.wg.Wait()
	return scanner.Err()
}
func (s *server) handle(ctx context.Context, req proto.Request) {
	var seq uint64
	var sendMu sync.Mutex
	send := func(data any) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		seq++
		if err := s.writer.Send(proto.Frame{Stream: req.ID, Seq: seq, Data: proto.JSON(data)}); err != nil {
			return err
		}
		return ctx.Err()
	}
	reply := func(result any, err error) {
		f := proto.Frame{ID: req.ID}
		if err != nil {
			f.Error = wireError(err)
		} else {
			f.Result = proto.JSON(result)
		}
		s.writer.Send(f)
	}
	var err error
	if !s.debug && (req.Method == "herdr.call" || req.Method == "herdr.watch" || req.Method == "file.tail") {
		reply(nil, &proto.Error{Code: "forbidden", Message: "requires --debug"})
		return
	}
	switch req.Method {
	case "hello":
		var version struct {
			Protocol  int   `json:"protocol"`
			Protocols []int `json:"protocols"`
		}
		if len(req.Params) > 0 {
			if e := json.Unmarshal(req.Params, &version); e != nil {
				reply(nil, &proto.Error{Code: "bad_request", Message: "invalid hello"})
				return
			}
		}
		if version.Protocol != 0 && version.Protocol != proto.Version {
			reply(nil, &proto.Error{Code: "incompatible_protocol", Message: "requires protocol 2"})
			return
		}
		if version.Protocols != nil {
			ok := false
			for _, v := range version.Protocols {
				if v == proto.Version {
					ok = true
				}
			}
			if !ok {
				reply(nil, &proto.Error{Code: "incompatible_protocol", Message: "requires protocol 2"})
				return
			}
		}
		status := map[string]any{"socket": s.client.Socket, "running": false, "version": nil, "protocol": nil}
		raw, e := s.client.Call(ctx, "ping", map[string]any{})
		if e == nil {
			var pong map[string]any
			if json.Unmarshal(raw, &pong) == nil {
				status["running"] = true
				status["version"] = pong["version"]
				status["protocol"] = pong["protocol"]
			}
		} else {
			status["error"] = e.Error()
		}
		launcher, _ := filepath.Abs(agentwire.Launcher())
		reply(coordapi.Hello{AgentSock: 2, Launcher: launcher, AgentBoot: agentBoot(), BuildID: s.build, Protocol: proto.Version, Herdr: status, Parsers: map[string]string{"claude": claude.Version, "codex": codex.Version}, RV: redact.Version, Profiles: coordapi.Profiles, Arch: runtime.GOOS + "/" + runtime.GOARCH}, nil)
		return
	case "screen.read":
		var p coordapi.TerminalParams
		if err = json.Unmarshal(req.Params, &p); err != nil {
			reply(nil, err)
			return
		}
		v, e := s.readScreen(ctx, p.Terminal)
		reply(v, e)
		return
	case "screen.watch":
		var p coordapi.TerminalParams
		if err = json.Unmarshal(req.Params, &p); err == nil {
			err = s.watchScreen(ctx, p, send)
		}
	case "agentsock.serve":
		if s.agentSocket == nil {
			reply(nil, fmt.Errorf("agent socket unavailable"))
			return
		}
		err = s.agentSocket.Serve(ctx, send)
	case "agentsock.files":
		var chunk agentwire.FileChunk
		if err = json.Unmarshal(req.Params, &chunk); err != nil {
			reply(nil, err)
			return
		}
		path, err := s.files.write(chunk)
		reply(map[string]string{"path": path}, attachmentCacheError(err))
		return
	case "files.read":
		var request coordapi.FileRead
		if err := json.Unmarshal(req.Params, &request); err != nil {
			reply(nil, err)
			return
		}
		reply(s.fileReads.read(ctx, request.Path, func(ctx context.Context) (coordapi.FileContents, error) {
			return openFile(ctx, request)
		}), nil)
		return
	case "files.delete":
		var p struct{ Term, Msg string }
		if err = json.Unmarshal(req.Params, &p); err != nil {
			reply(nil, err)
			return
		}
		reply(struct{}{}, attachmentCacheError(s.files.delete(p.Term, p.Msg)))
		return
	case "agentsock.reply", "agentsock.push":
		var relay agentwire.Relay
		if s.agentSocket == nil || json.Unmarshal(req.Params, &relay) != nil {
			reply(nil, fmt.Errorf("invalid agent socket relay"))
			return
		}
		err = s.agentSocket.Reply(ctx, relay)
		switch {
		case errors.Is(err, net.ErrClosed):
			err = &proto.Error{Code: "agent_socket_gone", Message: "agent socket connection closed"}
		case errors.Is(err, agentsock.ErrApprovalAnswered):
			err = &proto.Error{Code: "approval_answered_at_terminal", Message: err.Error()}
		}
		reply(struct{}{}, err)
		return
	case "agents.watch":
		err = (agentswatch.Service{Client: s.client, Resolver: s.transcriptResolver(), Checks: s.screenChecks, Boot: agentBoot()}).Watch(ctx, send)
	case "agents.process":
		var p coordapi.TerminalParams
		if err = json.Unmarshal(req.Params, &p); err != nil {
			reply(nil, err)
			return
		}
		a, err := s.client.Resolve(ctx, p.Terminal)
		if err != nil {
			reply(nil, err)
			return
		}
		reply((agentswatch.Service{Client: s.client, Boot: agentBoot()}).Process(ctx, a.Agent, a.Pane), nil)
		return
	case "agents.check_screen":
		var check coordapi.AgentScreenCheck
		if err = json.Unmarshal(req.Params, &check); err != nil || check.Terminal == "" || check.ID == "" {
			reply(nil, errors.New("invalid agent screen check"))
			return
		}
		select {
		case s.screenChecks <- check:
			reply(struct{}{}, nil)
		default:
			reply(nil, errors.New("agent screen checks are busy"))
		}
		return
	case "input.send":
		var p coordapi.SendParams
		if err = json.Unmarshal(req.Params, &p); err != nil {
			reply(nil, err)
			return
		}
		v, e := (inputsend.Service{Backend: s.client, Socket: s.client.Socket, Resolver: s.transcriptResolver()}).Send(ctx, p)
		reply(v, e)
		return
	case "input.verify":
		var p coordapi.VerifyParams
		if err = json.Unmarshal(req.Params, &p); err != nil {
			reply(nil, err)
			return
		}
		v, e := (inputsend.Service{Backend: s.client, Socket: s.client.Socket, Resolver: s.transcriptResolver()}).Verify(ctx, p)
		reply(v, e)
		return
	case "transcript.summaries":
		v, e := s.summaries(ctx, req.Params)
		reply(v, e)
		return
	case "herdr.call":
		var p struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err = json.Unmarshal(req.Params, &p); err != nil || p.Method == "" {
			reply(nil, fmt.Errorf("invalid herdr.call params"))
			return
		}
		if len(p.Params) == 0 {
			p.Params = proto.JSON(map[string]any{})
		}
		var result json.RawMessage
		result, err = s.client.Call(ctx, p.Method, p.Params)
		reply(result, err)
		return
	case "cancel":
		var p struct {
			ID string `json:"id"`
		}
		if err = json.Unmarshal(req.Params, &p); err != nil {
			reply(nil, err)
			return
		}
		s.mu.Lock()
		stop, ok := s.active[p.ID]
		if ok {
			stop()
		}
		s.mu.Unlock()
		reply(map[string]bool{"cancelled": ok}, nil)
		return
	case "file.tail":
		var p struct {
			Path   string `json:"path"`
			Offset int64  `json:"offset"`
		}
		if err = json.Unmarshal(req.Params, &p); err == nil {
			err = tail(ctx, p.Path, p.Offset, send)
		}
	case "transcript.open", "transcript.read", "transcript.fetch":
		result, e := s.transcriptCall(ctx, req.Method, req.Params)
		reply(result, e)
		return
	case "transcript.watch":
		var p struct {
			Key    string            `json:"key"`
			Cursor transcript.Cursor `json:"cursor"`
			Budget conv.Budget       `json:"budget"`
		}
		if err = json.Unmarshal(req.Params, &p); err == nil {
			err = s.transcriptResolver().Watch(ctx, p.Key, p.Cursor, nil, send, p.Budget)
		}
	case "herdr.watch":
		err = s.watch(ctx, send)
	default:
		reply(nil, &proto.Error{Code: "method_not_found", Message: req.Method})
		return
	}
	if ctx.Err() != nil {
		err = nil
	}
	seq++
	f := proto.Frame{Stream: req.ID, Seq: seq, Done: true}
	if err != nil {
		f.Error = wireError(err)
	}
	s.writer.Send(f)
}
