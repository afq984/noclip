// noclip serves the phone hub. It never connects directly to a herdr socket.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/afq984/noclip/internal/agentcli"
	"github.com/afq984/noclip/internal/agentcli/codexinstall"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/fileview"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/admin"
	"github.com/afq984/noclip/internal/hub/api"
	"github.com/afq984/noclip/internal/hub/approvals"
	"github.com/afq984/noclip/internal/hub/auth"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/channel"
	"github.com/afq984/noclip/internal/hub/history"
	"github.com/afq984/noclip/internal/hub/machines"
	"github.com/afq984/noclip/internal/hub/notify"
	"github.com/afq984/noclip/internal/hub/secrets"
	"github.com/afq984/noclip/internal/hub/sendq"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/hub/uploads"
	"github.com/afq984/noclip/internal/hub/webpush"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/transport"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

type settings struct {
	HoldDuration                                                time.Duration
	TailscaleLogins                                             []string
	CoordinatorArgs                                             []string
	Machines                                                    []machines.Profile
	PublicURL, PushSubject, Listen, Coordinator, Assets         string
	Dev, HostAgents                                             bool
	Expiry, NeedsDelay, FinishedDelay, ReminderDelay, DownDelay time.Duration
	Limits                                                      hub.SendLimits
	Queue                                                       sendq.Limits
	Attach                                                      blob.Limits
	Channel                                                     channel.Limits
	Retention                                                   store.Retention
}

func defaults() settings {
	return settings{HoldDuration: 10 * time.Minute, PublicURL: "http://127.0.0.1:8787", Listen: "127.0.0.1:8787", Expiry: 24 * time.Hour, NeedsDelay: 20 * time.Second, FinishedDelay: 20 * time.Second, ReminderDelay: 15 * time.Minute, DownDelay: 5 * time.Minute, Limits: hub.DefaultSendLimits(), Queue: sendq.DefaultLimits(), Attach: blob.DefaultLimits(), Channel: channel.DefaultLimits(), Retention: store.DefaultRetention()}
}

// The settings grammar is the TOML subset used by noclip: quoted strings, booleans,
// positive integers, arrays of strings and machine tables, with sections and inline comments.
func readSettings(path string, c *settings) error {
	return readSettingsMode(path, c, nil)
}

func readSettingsMode(path string, c *settings, ignored map[string]bool) error {
	f, e := os.Open(path)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	section := ""
	seen := map[string]bool{}
	var configured []machines.Profile
	for sc.Scan() {
		line := stripComment(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if line == "[[machines]]" {
				configured = append(configured, machines.Profile{})
				section = "machines"
				continue
			}
			if line != "[limits]" && line != "[delays]" && line != "[retention]" && line != "[channel]" && line != "[attach]" && line != "[approvals]" {
				return errors.New("unsupported settings section")
			}
			section = strings.Trim(line, "[]")
			if ignored != nil && section == "delays" {
				ignored["[delays]"] = true
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			if section == "machines" {
				return fmt.Errorf("invalid [[machines]] entry %d: expected key = value", len(configured))
			}
			return errors.New("invalid settings line")
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if section == "machines" {
			if err := readMachineField(&configured[len(configured)-1], k, v); err != nil {
				return fmt.Errorf("invalid [[machines]] entry %d: %w", len(configured), err)
			}
			continue
		}
		if section != "" {
			k = section + "." + k
		}
		if seen[k] {
			return errors.New("duplicate setting: " + k)
		}
		seen[k] = true
		if ignored != nil {
			if section == "delays" {
				continue
			}
			switch k {
			case "listen", "public_url", "tailscale_logins", "push_subject", "assets", "quick_replies", "host_agents":
				ignored[k] = true
				continue
			}
		}
		switch k {
		case "public_url", "push_subject", "listen", "coordinator", "assets":
			value, e := strconv.Unquote(v)
			if e != nil {
				return errors.New("settings strings require double quotes")
			}
			switch k {
			case "public_url":
				c.PublicURL = value
			case "push_subject":
				c.PushSubject = value
			case "listen":
				c.Listen = value
			case "coordinator":
				c.Coordinator = value
			case "assets":
				c.Assets = value
			}
		case "dev", "host_agents":
			b, e := strconv.ParseBool(v)
			if e != nil {
				return e
			}
			if k == "dev" {
				c.Dev = b
			} else {
				c.HostAgents = b
			}
		case "coordinator_args":
			if e = json.Unmarshal([]byte(v), &c.CoordinatorArgs); e != nil || len(c.CoordinatorArgs) > 16 {
				return errors.New("invalid coordinator_args")
			}
		case "tailscale_logins":
			if e = json.Unmarshal([]byte(v), &c.TailscaleLogins); e != nil || !strings.HasPrefix(v, "[") {
				return errors.New("invalid tailscale_logins")
			}
		default:
			n, e := strconv.Atoi(v)
			if e != nil || n < 0 || n == 0 && k != "channel.body_days" || n > 1<<30 {
				return errors.New("invalid positive integer setting: " + k)
			}
			switch k {
			case "approvals.hold_s":
				if n > 600 {
					return errors.New("approvals.hold_s exceeds ten minutes")
				}
				c.HoldDuration = time.Duration(n) * time.Second
			case "channel.body_bytes":
				if n > channel.MaxBody {
					return errors.New("channel.body_bytes exceeds protocol limit")
				}
				c.Channel.BodyBytes = n
			case "channel.unread_per_recipient":
				if n > 64 {
					return errors.New("channel.unread_per_recipient exceeds protocol limit")
				}
				c.Channel.Unread = n
			case "channel.sends_per_minute":
				c.Channel.PerMinute = n
			case "channel.body_days":
				c.Channel.BodyDays = min(n, 90)
			case "attach.image_mib":
				if n > 10 {
					return errors.New("image_mib exceeds attachment limit")
				}
				c.Attach.Image = int64(n) << 20
			case "attach.text_mib":
				if n > 1 {
					return errors.New("text_mib exceeds attachment limit")
				}
				c.Attach.Text = int64(n) << 20
			case "attach.message_mib":
				if n > 20 {
					return errors.New("message_mib exceeds attachment limit")
				}
				c.Attach.Message = int64(n) << 20
			case "attach.store_mib":
				if n > 2048 {
					return errors.New("store_mib exceeds attachment limit")
				}
				c.Attach.Store = int64(n) << 20
			case "attach.per_message":
				if n > 10 {
					return errors.New("per_message exceeds attachment limit")
				}
				c.Attach.PerMessage = n
			case "channel.stop_rings_per_turn":
				c.Channel.StopRingsPerTurn = n
			case "limits.queue_expiry_hours":
				if n > 8760 {
					return errors.New("queue expiry exceeds one year")
				}
				c.Expiry = time.Duration(n) * time.Hour
			case "limits.text_bytes":
				if n > 16384 {
					return errors.New("text_bytes exceeds protocol limit")
				}
				c.Limits.TextBytes = n
			case "limits.queue_per_agent":
				c.Limits.PerAgent = n
			case "limits.queue_per_device":
				c.Queue.PerDevice = n
			case "limits.hub_bytes":
				c.Queue.HubBytes = n
			case "delays.needs_you_s":
				c.NeedsDelay = time.Duration(n) * time.Second
			case "delays.finished_s":
				c.FinishedDelay = time.Duration(n) * time.Second
			case "delays.reminder_s":
				c.ReminderDelay = time.Duration(n) * time.Second
			case "delays.unreachable_s":
				c.DownDelay = time.Duration(n) * time.Second
			case "retention.sends_days":
				c.Retention.Sends = time.Duration(min(n, 36500)) * 24 * time.Hour
			case "retention.asks_days":
				c.Retention.Asks = time.Duration(min(n, 36500)) * 24 * time.Hour
			case "retention.notifications_days":
				c.Retention.Notifications = time.Duration(min(n, 36500)) * 24 * time.Hour
			default:
				return errors.New("unsupported setting: " + k)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	ids := make(map[string]bool, len(configured))
	for i, p := range configured {
		switch {
		case p.ID == "" || p.Name == "" || p.Target == "":
			return fmt.Errorf("invalid [[machines]] entry %d: id, name and target are required", i+1)
		case ids[p.ID]:
			return fmt.Errorf("invalid [[machines]] entry %d: duplicate id %q", i+1, p.ID)
		}
		ids[p.ID] = true
	}
	c.Machines = configured
	return nil
}

func readMachineField(profile *machines.Profile, key, raw string) error {
	var field *string
	switch key {
	case "id":
		field = &profile.ID
	case "name":
		field = &profile.Name
	case "target":
		field = &profile.Target
	default:
		return fmt.Errorf("unknown field %q", key)
	}
	if *field != "" {
		return fmt.Errorf("duplicate field %q", key)
	}
	value, err := strconv.Unquote(raw)
	if err != nil || !strings.HasPrefix(raw, "\"") || strings.TrimSpace(value) == "" || strings.ContainsFunc(value, unicode.IsControl) {
		return fmt.Errorf("%s must be a nonempty double-quoted string without control characters", key)
	}
	switch {
	case key == "id" && value == "local":
		return errors.New("id local is reserved")
	case key == "id" && !hub.ValidMachineID(value):
		return errors.New("id may contain only ASCII letters, digits, dots, underscores and hyphens and cannot be . or ..")
	case key == "target" && (strings.HasPrefix(value, "-") || strings.ContainsFunc(value, unicode.IsSpace)):
		return errors.New("target must be a single SSH destination")
	}
	*field = value
	return nil
}

func (c settings) validate() error {
	if len(c.TailscaleLogins) == 0 {
		return nil
	}
	if !strings.HasPrefix(c.Listen, "unix:") {
		return errors.New("tailscale_logins needs a unix: listen address; over TCP any local account can forge Tailscale-User-Login")
	}
	u, e := url.Parse(c.PublicURL)
	if e != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("tailscale_logins needs an https:// public_url")
	}
	return nil
}
func stripComment(s string) string {
	quoted, escaped := false, false
	for i, c := range s {
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && quoted {
			escaped = true
			continue
		}
		if c == '"' {
			quoted = !quoted
		}
		if c == '#' && !quoted {
			return strings.TrimSpace(s[:i])
		}
	}
	return strings.TrimSpace(s)
}
func xdg(env, fallback string) string {
	if v := os.Getenv(env); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, fallback)
}
func observedCodexModes(ctx context.Context) []agentcli.CodexMode {
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		runtime = xdg("XDG_STATE_HOME", ".local/state")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	data, err := admin.Call(ctx, filepath.Join(runtime, "noclip", "admin.sock"), admin.Request{Method: "integrations.codex_modes"})
	if err != nil {
		return nil
	}
	var modes []agentcli.CodexMode
	if json.Unmarshal(data, &modes) != nil {
		return nil
	}
	return modes
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == boxes.FolderWorkerArg {
		boxes.FolderWorker()
		return
	}
	last := os.Args[len(os.Args)-1] // the box's ID, of each of its launcher's stages
	// `noclip box start` replaces this process with the box, before any of
	// the hub's setup runs. It always reads the host's addresses and execs
	// pasta, which runs the network stage, netStage, in the box's own user
	// and network namespaces. That stage loads the box's rules and takes the
	// private step, which runs the launcher's inner stage, boxStage, in a
	// mount namespace of its own: no settings are read and nothing is
	// checked outside it. The box's DNS goes to the host's resolver.
	if len(os.Args) > 1 && os.Args[1] == "box" {
		startFailed("box", last, launch.Start(netStage, netip.Addr{}, append([]string{boxStage}, os.Args[2:]...)...))
	}
	// The launcher's look at one bind mount's folder, by itself.
	if len(os.Args) == 2 && os.Args[1] == launch.CheckStage {
		if err := launch.Check(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "noclip box:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == netStage {
		startFailed("box", last, launch.Network(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == boxStage {
		args, err := launch.Entered(os.Args[2:])
		var c launch.Config
		if err == nil {
			c, err = boxConfig(args, os.Getenv)
		}
		if err == nil {
			err = launch.Exec(c)
		}
		startFailed("box", last, err)
	}
	// `noclip host start` replaces this process with the host box, before any
	// of the hub's setup runs. It takes no argument, so it can start no other.
	if len(os.Args) > 1 && os.Args[1] == "host" {
		err := errors.New("usage: noclip host start")
		if len(os.Args) == 3 && os.Args[2] == "start" {
			err = launch.HostReexec(hostStage)
		}
		startFailed("host", launch.HostID, err)
	}
	if len(os.Args) == 2 && os.Args[1] == hostStage {
		c, err := hostConfig(os.Getenv)
		if err == nil {
			err = launch.Host(c)
		}
		startFailed("host", launch.HostID, err)
	}
	if len(os.Args) > 1 && os.Args[1] == "integrations" {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		code := agentcli.Integrations(ctx, os.Args[2:], os.Stdout, os.Stderr, agentcli.CodexIntegration{
			Edit: codexinstall.Edit, ValidLauncher: codexinstall.ValidLauncher, Modes: observedCodexModes,
		})
		cancel()
		os.Exit(code)
	}
	if agentcli.Handles(os.Args[1:]) {
		signal.Ignore(syscall.SIGPIPE)
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		code := agentcli.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
		cancel()
		os.Exit(code)
	}
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		if errors.Is(e, admin.ErrHeadless) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}
func run() error {
	fs := flag.NewFlagSet("noclip", flag.ContinueOnError)
	dir := fs.String("state", filepath.Join(xdg("XDG_STATE_HOME", ".local/state"), "noclip"), "private state directory")
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		runtime = xdg("XDG_STATE_HOME", ".local/state")
	}
	socket := fs.String("admin", filepath.Join(runtime, "noclip", "admin.sock"), "admin socket")
	config := fs.String("config", filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "noclip", "noclip.toml"), "settings file")
	headless := fs.Bool("headless", false, "serve only the agent channel and admin socket")
	assets := fs.String("assets", "", "PWA asset directory")
	coord := fs.String("coord", "", "single native coordinator override")
	arguments := os.Args[1:]
	commandFirst := ""
	if len(arguments) > 0 && !strings.HasPrefix(arguments[0], "-") {
		commandFirst = arguments[0]
		arguments = arguments[1:]
	}
	if e := fs.Parse(arguments); e != nil {
		return e
	}
	args := fs.Args()
	if commandFirst != "" {
		args = append([]string{commandFirst}, args...)
	}
	if len(args) == 0 {
		return errors.New("usage: noclip [flags] setup|serve|pair|approvals release|agents manage|agents unmanage|devices list|devices revoke ID|secrets rotate-vapid|doctor")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if args[0] == "setup" {
		if len(args) != 1 || fs.NFlag() != 0 {
			return errors.New("usage: noclip setup")
		}
		return setup(ctx)
	}
	if args[0] != "serve" {
		if *headless {
			return errors.New("--headless requires serve")
		}
		method := ""
		params := map[string]string{}
		switch {
		case args[0] == "approvals":
			var err error
			params, err = approvals.ReleaseArgs(args)
			if err != nil {
				return err
			}
			method = "approvals.release"
		case args[0] == "agents":
			request, err := admin.AgentsRequest(args)
			if err != nil {
				return err
			}
			method, params = request.Method, request.Params
		case len(args) == 1 && args[0] == "pair":
			method = "pair"
		case args[0] == "doctor" && (len(args) == 1 || len(args) == 2 && args[1] == "--text"):
			method = "doctor"
		case len(args) == 2 && args[0] == "devices" && args[1] == "list":
			method = "devices.list"
		case len(args) == 3 && args[0] == "devices" && args[1] == "revoke":
			method = "devices.revoke"
			params["device"] = args[2]
		case len(args) == 2 && args[0] == "secrets" && args[1] == "rotate-vapid":
			method = "secrets.rotate-vapid"
		default:
			return errors.New("unknown command")
		}
		out, e := admin.Call(ctx, *socket, admin.Request{Method: method, Params: params})
		if e != nil {
			return e
		}
		if method == "doctor" && len(args) == 2 {
			var v struct {
				Chat  channel.Stats
				Setup setupStatus
			}
			if err := json.Unmarshal(out, &v); err != nil {
				return err
			}
			fmt.Printf("chat: %d owner threads, %d messages (%d deleted), %.1f MiB of text; %d attachments, %.1f MiB of %.0f MiB\n",
				v.Chat.Threads, v.Chat.Messages, v.Chat.Deleted, float64(v.Chat.TextBytes)/(1<<20), v.Chat.Attachments,
				float64(v.Chat.BlobBytes)/(1<<20), float64(v.Chat.StoreBytes)/(1<<20))
			fmt.Printf("setup: linger %s; ~/.local/bin/noclip %s; noclip.service %s; noclip-box@.service %s; noclip-host.service %s; resolver: %s\n",
				v.Setup.Linger, v.Setup.Binary, v.Setup.HubUnit, v.Setup.BoxUnit, v.Setup.HostUnit, v.Setup.Resolver)
		} else {
			fmt.Println(string(out))
		}
		return nil
	}
	if len(args) != 1 {
		return errors.New("unexpected arguments")
	}
	cfg := defaults()
	if *headless {
		ignored := map[string]bool{}
		if e := readSettingsMode(*config, &cfg, ignored); e != nil {
			return e
		}
		if *assets != "" {
			ignored["assets"] = true
		}
		var names []string
		for name := range ignored {
			names = append(names, name)
		}
		slices.Sort(names)
		if len(names) != 0 {
			fmt.Fprintln(os.Stderr, "warning: headless ignores "+strings.Join(names, ", "))
		}
	} else {
		if e := readSettings(*config, &cfg); e != nil {
			return e
		}
		if *assets != "" {
			cfg.Assets = *assets
		}
		if e := cfg.validate(); e != nil {
			return e
		}
	}
	if *coord != "" {
		cfg.Coordinator = *coord
	}
	// Boxes are looked at before the store, the coordinators and any listener.
	serving := hubServing{State: *dir, Admin: *socket, Config: *config, Headless: *headless, Cfg: cfg}
	serving.Cwd, _ = os.Getwd() // box paths need both, and say so
	serving.Exe, _ = os.Executable()
	used, off, e := startupBoxes(ctx, serving)
	if e != nil {
		return e
	}
	db, e := store.Open(*dir)
	if e != nil {
		return e
	}
	registry := state.New(db)
	// before anything changes a box
	host := &hubBoxes{db: db, off: off, hostAgents: cfg.HostAgents && !*headless, programs: hubPrograms(xdg("XDG_DATA_HOME", ".local/share"))}
	host.tell, host.read = tellBox(db, registry, host)
	host.doing, host.elsewhere, host.left = registry.Doing, registry.Elsewhere, registry.Left
	host.recalled = registry.Recalled
	host.shown = func(box string) []hub.Agent {
		host.read(box)
		return slices.DeleteFunc(registry.All(), func(a hub.Agent) bool { return a.M != "box:"+box })
	}
	defer host.close()
	copies := filepath.Join(xdg("XDG_DATA_HOME", ".local/share"), "noclip", "attached")
	if host.hostAgents || off == nil {
		host.files = &boxes.Attachments{Blobs: db.BlobDir(), Copies: copies, Limits: cfg.Attach.OrDefault()}
	}
	if !used && off == nil { // Only records may remain. A store without boxes has no such table.
		db.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM boxes WHERE phase='deleting')").Scan(&used)
	}
	if used && off == nil || host.hostAgents {
		if _, e := host.on(); e != nil {
			fmt.Fprintln(os.Stderr, "noclip: boxes can't start:", e)
			off = e
		} else if err := host.programs(); err != nil {
			// The units can outlive this hub. They have the serving hub's
			// programs in the same place, including after a downgrade.
			fmt.Fprintln(os.Stderr, "noclip: could not refresh noclip-msg and noclip-ops for running agents:", err)
		}
	}
	binaries, e := coordinatorPaths(*dir, cfg.Coordinator)
	if e != nil {
		return e
	}
	manager := machines.New(registry, machines.List, machines.Connector(transport.Config{Binaries: binaries, Args: cfg.CoordinatorArgs, Stderr: &machines.SafeStderr{}}))
	manager.Configured = cfg.Machines
	if err := boxes.PruneUploads(ctx, db); err != nil {
		fmt.Fprintln(os.Stderr, "could not finish deleting attachments:", err)
	}
	files, e := uploads.New(ctx, db, cfg.Attach, func(ids []string) { boxes.RemoveAttached(copies, ids) })
	if e != nil {
		return e
	}
	agentChannel, e := channel.NewWithUploads(ctx, db, cfg.Channel, files)
	if e != nil {
		return e
	}
	channelService := channel.NewService(agentChannel, registry.All, cfg.Dev && os.Getenv("NOCLIP_TEST_FAULT") == "send.after_commit")
	channelService.Headless = *headless
	var approvalService *approvals.Service
	registry.IgnoreApprovalSettings = *headless
	manager.AgentSocket = channelService.Serve
	manager.AgentGone = channelService.Gone
	db.Retention = cfg.Retention
	var web *webHub
	unstoppable := off != nil // the app can't stop a box
	if !*headless {
		approvalService = approvals.New(db, registry, cfg.HoldDuration)
		approvalService.CheckProcess = manager.ApprovalProcess
		channelService.Approvals = approvalService
		registry.ExactGone = approvalService.Gone
		registry.CheckScreen = func(ref hub.AgentRef, id string) { go manager.CheckScreen(ctx, ref, id) }
		manager.LinkLost = approvalService.LinkLost
		web, e = prepareWeb(ctx, cfg, *dir, db, registry, manager, files, channelService, approvalService)
		if e != nil {
			return e
		}
		defer web.close()
		if host.runKey, e = base64.RawURLEncoding.DecodeString(web.auth.Info().HMACKey); e != nil {
			return e
		}
		// With the host on, boxes that are off are refused one by one: telling
		// the app that boxes are off would hide the host too.
		shown := off
		if host.usable() {
			shown = nil
		}
		web.handler.Boxes = showBoxes(ctx, db, registry, shown, host.hostAgents)
		web.handler.Boxes.Create, web.handler.Boxes.Power = host.create(serving), host.power(serving)
		host.drain = web.handler.Notify.Drain
		if off == nil {
			web.handler.Boxes.CopyLogin, web.handler.Boxes.SetHarness = host.copyLogin(serving), host.setHarness(serving)
			web.handler.Boxes.Delete = func(id string, leave bool) error {
				m, s, err := host.ready(serving, id)
				if err != nil {
					return err
				}
				return m.Delete(id, s, leave)
			}
		}
		web.handler.Boxes.Start, web.handler.Boxes.Stop = host.start(serving), host.stop(serving)
		web.handler.Boxes.Resume = host.resume(serving)
		web.handler.Boxes.EndLeft = host.endLeft(serving)
		web.handler.Boxes.Models, web.handler.Boxes.Configure = host.models, host.configure
		web.handler.Boxes.Rename, web.handler.Boxes.Commands, web.handler.Boxes.Remove = host.rename, host.commands, host.remove
		web.handler.Boxes.Converse, web.handler.Boxes.Send, web.handler.Boxes.Cancel = host.converse, host.send, host.cancel
		web.handler.Boxes.Changed = host.read
		web.handler.Boxes.FileOut = host.fileOut
		if host.hostAgents {
			web.handler.Boxes.Files = &fileview.Pool{}
			if host.usable() {
				picker := boxes.NewFolderBrowser(db, os.Getenv("HOME"), xdg("XDG_DATA_HOME", ".local/share"), xdg("XDG_CONFIG_HOME", ".config"), *dir)
				web.handler.Boxes.Folders = picker
				if off == nil { // the host alone has no box to mount anything into
					web.handler.Boxes.Bind, web.handler.Boxes.Unbind = host.bind(serving, picker), host.unbind(serving)
				}
			}
			web.handler.Boxes.Picture = host.picture
			if computer, ok := web.handler.Local.(*history.Computer); ok {
				computer.Mark(host.mark)
			}
		}
		if host.files != nil {
			web.handler.Boxes.Attach = &host.files.Limits
		}
		unstoppable = unstoppable || web.handler.Boxes.Off != "" // box records that can't be listed turn boxes off too
		host.supervise(ctx, serving)                             // once the app's list is filled
	}
	if *headless && host.manager != nil && off == nil {
		if s, err := host.setups(serving); err == nil {
			host.manager.ResumeDeletes(ctx, s)
		}
	}
	if used && unstoppable { // beside the start: a user manager that hangs mustn't delay it
		logCtx, stopLog := context.WithCancel(ctx)
		var logged sync.WaitGroup
		defer logged.Wait()
		defer stopLog()
		logged.Go(func() { logRunningBoxes(logCtx) })
	}
	adm, e := admin.Listen(*socket, func(ctx context.Context, r admin.Request) (any, error) {
		switch r.Method {
		case "approvals.release":
			if approvalService == nil {
				return map[string]int{"released": 0}, nil
			}
			var target *hub.AgentRef
			if r.Params["all"] != "true" {
				ref, err := registry.Resolve(r.Params["machine"], r.Params["target"])
				if err != nil {
					return nil, approvals.NotFound
				}
				target = &ref
			}
			return map[string]int{"released": approvalService.ReleaseAgent(target)}, nil
		case "agents.manage", "agents.unmanage":
			return admin.Agents(ctx, registry, r)
		case "integrations.codex_modes":
			modes := []agentcli.CodexMode{}
			for _, agent := range registry.All() {
				if agent.Kind != "codex" || agent.Stale || agent.Box != nil {
					continue
				}
				mode := agent.CodexMode
				if mode == "" {
					mode = "unknown"
				}
				modes = append(modes, agentcli.CodexMode{Machine: agent.M, Terminal: agent.Term, Mode: mode})
			}
			return modes, nil
		case "doctor":
			stats, err := agentChannel.Stats(ctx)
			if err != nil {
				return nil, err
			}
			info := map[string]any{
				"chat": stats, "headless": *headless, "listen": "", "tailscaleLogins": 0, "machines": registry.Machines(),
				"coordinatorIntegration": fmt.Sprintf("requires coordinator protocol %d; amd64/arm64 selected on target", proto.Version),
			}
			home, _ := os.UserHomeDir()
			exe, _ := os.ReadFile("/proc/self/exe")
			info["setup"] = readSetupStatus(ctx, home, xdg("XDG_CONFIG_HOME", ".config"), exe)
			if web != nil {
				info["hubId"] = web.auth.Info().HubID
				info["listen"] = web.address
				info["tailscaleLogins"] = len(cfg.TailscaleLogins)
			}
			return info, nil
		case "pair", "devices.list", "devices.revoke", "secrets.rotate-vapid":
			if web == nil {
				return nil, admin.ErrHeadless
			}
			return web.admin(ctx, r)
		}
		return nil, errors.New("unknown command")
	})
	if e != nil {
		return e
	}
	defer adm.Close()
	bg, stop := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	defer func() {
		if approvalService != nil {
			approvalService.ReleaseAgent(nil)
		}
		stop()
		workers.Wait()
	}()
	workers.Go(func() { manager.Run(bg) })
	workers.Go(func() { retention(bg, db, files, agentChannel) })
	if web != nil {
		workers.Go(func() {
			t := time.NewTicker(500 * time.Millisecond)
			defer t.Stop()
			for {
				web.handler.RefreshChat(bg)
				select {
				case <-bg.Done():
					return
				case <-t.C:
				}
			}
		})
	}
	if web == nil {
		<-ctx.Done()
		return nil
	}
	workers.Go(func() { web.notify.Run(bg) })
	errCh := make(chan error, 1)
	go func() { errCh <- web.server.Serve(web.listener) }()
	select {
	case <-ctx.Done():
	case e = <-errCh:
		if e != http.ErrServerClosed {
			return e
		}
	}
	host.bar()
	web.closeClients()
	shutdown, stopShutdown := context.WithTimeout(context.Background(), 12*time.Second)
	defer stopShutdown()
	return web.server.Shutdown(shutdown)
}

type webHub struct {
	server   *http.Server
	listener net.Listener
	handler  *api.Server
	queue    *sendq.Queue
	notify   *notify.Manager
	auth     *auth.Auth
	address  string
	stateDir string
}

func prepareWeb(ctx context.Context, cfg settings, dir string, db *store.Store, registry *state.Registry, manager *machines.Manager, files *uploads.Store, chat *channel.Service, approvalService *approvals.Service) (*webHub, error) {
	listener, err := listenHTTP(cfg.Listen)
	if err != nil {
		return nil, err
	}
	address := listener.Addr().String()
	if listener.Addr().Network() == "unix" {
		address = "unix:" + address
	}
	keys, err := secrets.Load(dir)
	if err != nil {
		listener.Close()
		return nil, err
	}
	authn := auth.New(db, keys)
	queue := sendq.New(db, registry, manager)
	queue.Approvals = approvalService
	queue.Expiry, queue.Limits = cfg.Expiry, cfg.Queue
	queue.Limits.SendLimits = cfg.Limits
	if err = queue.Recover(ctx); err != nil {
		queue.Close()
		listener.Close()
		return nil, err
	}
	manager.OnReady = queue.StartReconcile
	notifications := notify.New(db, registry, &webpush.Sender{Key: keys.VAPID, Subject: cfg.PushSubject})
	notifications.NeedsDelay, notifications.FinishedDelay = cfg.NeedsDelay, cfg.FinishedDelay
	notifications.ReminderDelay, notifications.DownDelay = cfg.ReminderDelay, cfg.DownDelay
	if err = notifications.PruneKeys(ctx); err != nil {
		queue.Close()
		listener.Close()
		return nil, err
	}
	if cfg.PushSubject == "" {
		fmt.Fprintln(os.Stderr, "push_subject is unset; push delivery is unavailable")
	}
	handler := &api.Server{Approvals: approvalService, Auth: authn, Store: db, State: registry, Queue: queue, Limits: cfg.Limits, Notify: notifications, Uploads: files, Chat: chat, Coords: manager, PublicURL: cfg.PublicURL, Dev: cfg.Dev, TailscaleLogins: cfg.TailscaleLogins}
	if home, err := os.UserHomeDir(); err == nil {
		computer := history.New(home)
		handler.Local, handler.Files = computer, computer
	}
	if cfg.Assets != "" {
		handler.Assets = os.DirFS(cfg.Assets)
	}
	queue.OnFrame = handler.PublishFrame
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 65 * time.Second, MaxHeaderBytes: 16 << 10}
	return &webHub{server: server, listener: listener, handler: handler, queue: queue, notify: notifications, auth: authn, address: address, stateDir: dir}, nil
}

func (w *webHub) closeClients() {
	w.handler.Close()
	w.queue.Close()
}

func (w *webHub) close() {
	w.closeClients()
	w.server.Close()
	w.listener.Close()
}

func (w *webHub) admin(ctx context.Context, r admin.Request) (any, error) {
	switch r.Method {
	case "pair":
		code, e := w.auth.Mint(ctx)
		return map[string]string{"code": code, "url": w.handler.PublicURL}, e
	case "devices.list":
		return w.auth.Devices(ctx, "")
	case "devices.revoke":
		return map[string]bool{"ok": true}, w.auth.Revoke(ctx, r.Params["device"])
	case "secrets.rotate-vapid":
		next := w.auth.Info()
		key, e := secrets.Key()
		if e != nil {
			return nil, e
		}
		next.VAPID = key
		if e = secrets.Save(w.stateDir, &next); e != nil {
			return nil, e
		}
		if e = w.notify.RotateVAPID(ctx, key); e != nil {
			return nil, e
		}
		w.auth.SetVAPID(key)
		w.handler.Reconnect()
		return map[string]string{"vapidKey": key.Pub}, nil
	}
	return nil, errors.New("unknown command")
}

func retention(ctx context.Context, s *store.Store, files *uploads.Store, agentChannel *channel.Channel) {
	minute := time.NewTicker(time.Minute)
	defer minute.Stop()
	hourly := time.NewTicker(time.Hour)
	daily := time.NewTicker(24 * time.Hour)
	defer hourly.Stop()
	defer daily.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-minute.C:
			_ = agentChannel.Sweep(ctx)
			_ = files.Sweep(ctx)
			s.Checkpoint()
		case now := <-hourly.C:
			_ = agentChannel.Retain(ctx)
			s.Retain(ctx, now)
		case <-daily.C:
			s.DB.ExecContext(ctx, "PRAGMA optimize")
		}
	}
}
