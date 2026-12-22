package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/hub/admin"
	"github.com/afq984/noclip/internal/proto"
	"github.com/afq984/noclip/internal/testherdr"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSettingsSafetyLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "noclip.toml")
	data := `public_url = "https://hub.example"
push_subject = "mailto:operator@example.com" # comment
[limits]
queue_expiry_hours = 24
text_bytes = 1000
queue_per_agent = 4
hub_bytes = 100000
[delays]
needs_you_s = 30
[retention]
sends_days = 7
`
	if e := os.WriteFile(path, []byte(data), 0600); e != nil {
		t.Fatal(e)
	}
	c := defaults()
	if e := readSettings(path, &c); e != nil {
		t.Fatal(e)
	}
	if c.Expiry != 24*time.Hour || c.NeedsDelay != 30*time.Second || c.Limits.TextBytes != 1000 || c.Retention.Sends != 7*24*time.Hour {
		t.Fatal(c)
	}
	for _, bad := range []string{"[limits]\ntext_bytes = 20000", "[limits]\nqueue_expiry_hours = -1", "unrecognised = 1", "dev = true\ndev = false"} {
		os.WriteFile(path, []byte(bad), 0600)
		c = defaults()
		if readSettings(path, &c) == nil {
			t.Fatalf("accepted invalid settings %q", bad)
		}
	}
}

func TestConfiguredMachines(t *testing.T) {
	const data = `coordinator_args = ["--herdr-session", "work"]
[[machines]]
id = "Site.2_sandbox-west"
name = "Application #1"
target = "builder@build-host" # SSH destination

[limits]
text_bytes = 1000

[[machines]]
id = "sandbox"
name = "Sandbox"
target = "local"
`
	path := filepath.Join(t.TempDir(), "noclip.toml")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, headless := range []bool{false, true} {
		cfg := defaults()
		var ignored map[string]bool
		if headless {
			ignored = map[string]bool{}
		}
		if err := readSettingsMode(path, &cfg, ignored); err != nil {
			t.Fatal(err)
		}
		if len(cfg.Machines) != 2 || cfg.Limits.TextBytes != 1000 ||
			len(cfg.CoordinatorArgs) != 2 || cfg.CoordinatorArgs[1] != "work" {
			t.Fatalf("settings: %+v", cfg)
		}
		first, second := cfg.Machines[0], cfg.Machines[1]
		if first.ID != "Site.2_sandbox-west" || first.Name != "Application #1" || first.Target != "builder@build-host" ||
			second.ID != "sandbox" || second.Name != "Sandbox" || second.Target != "local" {
			t.Fatalf("machines: %+v", cfg.Machines)
		}
	}
}

func TestInvalidConfiguredMachines(t *testing.T) {
	const valid = "[[machines]]\nid = \"sandbox\"\nname = \"Sandbox\"\ntarget = \"build-host\"\n"
	for _, tc := range []struct{ name, data, want string }{
		{"missing", "[[machines]]\nid = \"sandbox\"\n", "id, name and target are required"},
		{"empty", strings.Replace(valid, "Sandbox", "", 1), "name must be a nonempty"},
		{"reserved", strings.Replace(valid, "\"sandbox\"", "\"local\"", 1), "id local is reserved"},
		{"colon", strings.Replace(valid, "\"sandbox\"", "\"site:sandbox\"", 1), "id may contain only"},
		{"slash", strings.Replace(valid, "\"sandbox\"", "\"site/sandbox\"", 1), "id may contain only"},
		{"dot segment", strings.Replace(valid, "\"sandbox\"", "\"..\"", 1), "id may contain only"},
		{"non-ASCII", strings.Replace(valid, "\"sandbox\"", "\"cafè\"", 1), "id may contain only"},
		{"duplicate ID", valid + valid, "duplicate id"},
		{"duplicate field", valid + "name = \"Other\"\n", "duplicate field"},
		{"unknown field", valid + "host = \"Other\"\n", "unknown field"},
		{"unquoted", strings.Replace(valid, "\"build-host\"", "build-host", 1), "double-quoted string"},
		{"SSH option", strings.Replace(valid, "build-host", "-V", 1), "single SSH destination"},
		{"SSH args", strings.Replace(valid, "build-host", "build-host extra", 1), "single SSH destination"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "noclip.toml")
			if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := defaults()
			err := readSettings(path, &cfg)
			if err == nil || !strings.HasPrefix(err.Error(), "invalid [[machines]] entry ") ||
				!strings.Contains(err.Error(), tc.want) || strings.ContainsRune(err.Error(), '\n') {
				t.Fatalf("invalid machine diagnostic: %v", err)
			}
		})
	}
}

func TestServeAndAdminCLIIsolated(t *testing.T) {
	root := resolverRoot(t)
	if root == "" {
		return
	}
	dir, e := os.MkdirTemp("/tmp", "noclip-cli-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	binary := testherdr.RequireBinary(t, "NOCLIP_BIN")
	configDir := filepath.Join(dir, "config", "noclip")
	if e = os.MkdirAll(configDir, 0700); e != nil {
		t.Fatal(e)
	}
	config := filepath.Join(configDir, "noclip.toml")
	httpSocket := filepath.Join(dir, "http.sock")
	const publicURL = "https://hub.example.com"
	if e = os.WriteFile(config, []byte("listen = \"unix:"+httpSocket+"\"\npublic_url = \""+publicURL+"\"\ntailscale_logins = [\"owner@example.com\"]\ncoordinator = \"/nonexistent-test-coordinator\"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	socket := filepath.Join(dir, "runtime", "noclip", "admin.sock")
	cmd := exec.Command(binary, "serve")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "XDG_CONFIG_HOME=" + filepath.Join(dir, "config"), "XDG_STATE_HOME=" + filepath.Join(dir, "xdg-state"), "XDG_RUNTIME_DIR=" + filepath.Join(dir, "runtime"),
		"XDG_DATA_HOME=" + filepath.Join(dir, "data"), "XDG_CACHE_HOME=" + filepath.Join(dir, "cache"),
	}
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() {
		cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	for {
		if _, e := admin.Call(ctx, socket, admin.Request{Method: "doctor"}); e == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("serve failed to start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	run := func(command ...string) string {
		t.Helper()
		c := exec.Command(binary, command...)
		c.Env = cmd.Env
		out, e := c.CombinedOutput()
		if e != nil {
			t.Fatalf("%v: %v %s", command, e, out)
		}
		return string(out)
	}
	for _, check := range []struct {
		args []string
		want string
	}{
		{[]string{"agents", "manage", "worker"}, "usage: noclip agents manage"},
		{[]string{"agents", "manage", "worker", "--by", "owner"}, "unknown_manager"},
	} {
		c := exec.Command(binary, check.args...)
		c.Env = cmd.Env
		out, err := c.CombinedOutput()
		if err == nil || !strings.Contains(string(out), check.want) {
			t.Fatalf("%v: want %s, got %v %s", check.args, check.want, err, out)
		}
	}
	var mark struct {
		M, Term string
		Managed bool
	}
	if err := json.Unmarshal([]byte(run("agents", "unmanage", "worker")), &mark); err != nil {
		t.Fatal(err)
	}
	if mark.M != "local" || mark.Term != "worker" || mark.Managed {
		t.Fatal(mark)
	}
	var paired map[string]string
	if e = json.Unmarshal([]byte(run("pair")), &paired); e != nil || len(paired["code"]) != 8 {
		t.Fatal(paired, e)
	}
	doctor := run("doctor")
	if !strings.Contains(doctor, fmt.Sprintf("requires coordinator protocol %d", proto.Version)) || !strings.Contains(doctor, "unix:"+httpSocket) || !strings.Contains(doctor, `"tailscaleLogins":1`) || strings.Contains(doctor, "owner@example.com") {
		t.Fatal("doctor missing integration status")
	}
	if !strings.Contains(doctor, `"setup":{"linger":"`) || !strings.Contains(doctor, `"binary":"missing","hubUnit":"missing","boxUnit":"missing","hostUnit":"missing","resolver":"ok"}`) {
		t.Fatal("doctor missing setup status:", doctor)
	}
	if text := run("doctor", "--", "--text"); !strings.Contains(text, "\nsetup: linger ") || !strings.HasSuffix(text, "; ~/.local/bin/noclip missing; noclip.service missing; noclip-box@.service missing; noclip-host.service missing; resolver: ok\n") {
		t.Fatal("doctor --text missing setup line:", text)
	}
	if err := os.Remove(root + "/etc/resolv.conf"); err != nil {
		t.Fatal(err)
	}
	if text := run("doctor", "--", "--text"); !strings.Contains(text, "resolver: boxes can't start on this host: lstat /etc/resolv.conf: no such file") {
		t.Fatal("doctor --text missed resolver change:", text)
	}
	if strings.TrimSpace(run("devices", "list")) != "[]" {
		t.Fatal("unexpected device")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", httpSocket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 4 * time.Second}
	headers := http.Header{
		"X-Forwarded-Host":     {"hub.example.com"},
		"X-Forwarded-Proto":    {"https"},
		"X-Forwarded-For":      {"192.0.2.2"},
		"Tailscale-User-Login": {"OWNER@example.com"},
	}
	p := connectPhone(t, "http://localhost", publicURL, paired["code"], client, headers)
	p.c.CloseNow()
	for _, path := range []string{"/", "/v1/meta", "/v1/pair", "/v1/ws"} {
		req, _ := http.NewRequest("GET", "http://localhost"+path, nil)
		req.Header = headers.Clone()
		req.Header.Del("Tailscale-User-Login")
		req.Header.Set("Origin", publicURL)
		if path == "/v1/ws" {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
		}
		resp, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("missing login on %s: %s", path, resp.Status)
		}
	}
	if !strings.Contains(run("secrets", "rotate-vapid"), "vapidKey") {
		t.Fatal("rotation failed")
	}
	// Close idle and speculative HTTP transport dials before stopping the server.
	// net/http.Shutdown otherwise waits for StateNew connections to age past 5 s.
	transport.CloseIdleConnections()
	cmd.Process.Signal(syscall.SIGTERM)
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
		done <- nil
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not stop")
	}
	checkBaseStore(t, filepath.Join(dir, "xdg-state", "noclip", "hub.db"), false)
	if _, e := os.Lstat(httpSocket); !os.IsNotExist(e) {
		t.Fatalf("HTTP socket survived process shutdown: %v", e)
	}
}

// Inspect the stopped binary's database directly, without running migrations.
func checkBaseStore(t *testing.T, path string, populated bool) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, objects, marker int
	err = db.QueryRow(`SELECT user_version,
		(SELECT count(*) FROM sqlite_schema WHERE lower(name)='boxes' OR lower(name) GLOB 'box_*'),
		(SELECT count(*) FROM meta WHERE k='box_schema') FROM pragma_user_version`).Scan(&version, &objects, &marker)
	if err != nil || version != 12 || objects != 0 || marker != 0 {
		t.Fatalf("base %d, box objects %d, markers %d: %v", version, objects, marker, err)
	}
	if populated {
		var rows string
		if err := db.QueryRow("SELECT group_concat(terminal) FROM managed_agents").Scan(&rows); err != nil || rows != "kept" {
			t.Fatal(rows, err)
		}
	}
}

func TestHeadlessServeUsesNoHTTPListener(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "noclip-headless-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "state", "hub.db")
	runHeadlessServe(t, dir)
	checkBaseStore(t, path, false)

	// Migration 12 only deletes marks without a manager. Restore one to exercise
	// the populated version 11 upgrade, then serve the resulting 12 again.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO managed_agents VALUES
		('local','kept','local','owner',1),('local','obsolete',NULL,NULL,2);
		PRAGMA user_version=11`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, version := range []int{11, 12} {
		t.Logf("serving populated base %d", version)
		runHeadlessServe(t, dir)
		checkBaseStore(t, path, true)
	}
}

func runHeadlessServe(t *testing.T, dir string) {
	t.Helper()
	binary := testherdr.RequireBinary(t, "NOCLIP_BIN")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	settings := filepath.Join(dir, "settings.toml")
	httpSocket := filepath.Join(dir, "http.sock")
	if err := os.WriteFile(settings, []byte("listen = \"unix:"+httpSocket+"\"\npublic_url = \"ignored\"\n[delays]\nfinished_s = 3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	adminSocket := filepath.Join(dir, "admin.sock")
	cmd := exec.CommandContext(ctx, "/usr/bin/env", "-u", "HERDR_SOCKET_PATH", "-u", "HERDR_BIN_PATH", binary,
		"serve", "--headless", "--config", settings, "--coord", "/bin/true", "--admin", adminSocket, "--state", filepath.Join(dir, "state"))
	cmd.Env = []string{"HOME=" + dir, "PATH=" + dir}
	var output strings.Builder
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for {
		if got, err := admin.Call(ctx, adminSocket, admin.Request{Method: "doctor"}); err == nil {
			if !strings.Contains(string(got), `"headless":true`) || !strings.Contains(string(got), `"listen":""`) {
				t.Fatal(string(got))
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatal("headless serve did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got, err := admin.Call(ctx, adminSocket, admin.Request{Method: "approvals.release", Params: map[string]string{"all": "true"}}); err != nil || string(got) != `{"released":0}` {
		t.Fatalf("headless release: %s %v", got, err)
	}
	if _, err := os.Lstat(httpSocket); !os.IsNotExist(err) {
		t.Fatalf("HTTP socket status: %v", err)
	}
	pair := exec.CommandContext(ctx, "/usr/bin/env", "-u", "HERDR_SOCKET_PATH", "-u", "HERDR_BIN_PATH", binary, "pair", "--admin", adminSocket)
	pair.Env = cmd.Env
	got, err := pair.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || string(got) != "headless\n" {
		t.Fatal(string(got), err)
	}
	if err = cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Wait(); err != nil || !strings.Contains(output.String(), "warning: headless ignores [delays], listen, public_url") {
		t.Fatal(err, output.String())
	}
}

func TestTailscaleSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "noclip.toml")
	for _, tc := range []struct{ config, errorText string }{
		{`tailscale_logins = ["owner@example.com"]`, "tailscale_logins needs a unix: listen address; over TCP any local account can forge Tailscale-User-Login"},
		{"listen = \"unix:/tmp/example.sock\"\ntailscale_logins = [\"owner@example.com\"]", "tailscale_logins needs an https:// public_url"},
		{"listen = \"unix:/tmp/example.sock\"\npublic_url = \"https://hub.example.com\"\ntailscale_logins = [\"owner@example.com\", \"other@example.com\"]", ""},
		{`tailscale_logins = []`, ""},
		{"", ""},
	} {
		if e := os.WriteFile(path, []byte(tc.config), 0600); e != nil {
			t.Fatal(e)
		}
		c := defaults()
		if e := readSettings(path, &c); e != nil {
			t.Fatal(e)
		}
		e := c.validate()
		if tc.errorText == "" && e != nil || tc.errorText != "" && (e == nil || e.Error() != tc.errorText) {
			t.Fatalf("config %q: %v", tc.config, e)
		}
	}
}

func TestNonLoopbackTraces(t *testing.T) {
	ipv4 := func(ip string) string {
		return `connect(5, {sa_family=AF_INET, sin_port=htons(443), sin_addr=inet_addr("` + ip + `")}, 16) = 0`
	}
	ipv6 := func(ip string) string {
		return `connect(5, {sa_family=AF_INET6, sin6_port=htons(443), sin6_flowinfo=htonl(0), inet_pton(AF_INET6, "` + ip + `", &sin6_addr), sin6_scope_id=0}, 28) = 0`
	}
	loopbackV4 := ipv4("127.0.0.1")
	loopbackV6 := ipv6("::1")
	badV4 := ipv4("10.0.0.1")
	badV6 := ipv6("2001:db8::1")
	noAddress := `read(3, "hello", 5) = 5`
	mixed := strings.Join([]string{loopbackV4, badV4, noAddress, loopbackV6, badV6}, "\n")
	loopbackAndBad := `connect(5, {sa_family=AF_INET, sin_port=htons(443), sin_addr=inet_addr("127.0.0.1")}, 16) = 0; connect(6, {sa_family=AF_INET, sin_port=htons(443), sin_addr=inet_addr("10.0.0.1")}, 16) = 0`
	twoBad := `connect(5, {sa_family=AF_INET, sin_port=htons(443), sin_addr=inet_addr("10.0.0.1")}, 16) = 0; connect(6, {sa_family=AF_INET, sin_port=htons(443), sin_addr=inet_addr("192.0.2.1")}, 16) = 0`
	for _, tc := range []struct {
		name string
		log  string
		want []string
	}{
		{name: "ipv4 loopback", log: loopbackV4},
		{name: "ipv4 loopback range", log: ipv4("127.0.0.2")},
		{name: "ipv6 loopback", log: loopbackV6},
		{name: "ipv4-mapped loopback", log: ipv6("::ffff:127.0.0.1")},
		{name: "no address", log: noAddress},
		{name: "empty log", log: ""},
		{name: "private ipv4", log: badV4, want: []string{badV4}},
		{name: "global ipv6", log: badV6, want: []string{badV6}},
		{name: "ipv4-mapped private", log: ipv6("::ffff:10.0.0.1"), want: []string{ipv6("::ffff:10.0.0.1")}},
		{name: "unparseable address", log: ipv4("not-an-ip"), want: []string{ipv4("not-an-ip")}},
		{name: "loopback and non-loopback on one line", log: loopbackAndBad, want: []string{loopbackAndBad}},
		{name: "two non-loopback on one line", log: twoBad, want: []string{twoBad}},
		{name: "mixed multi-line", log: mixed, want: []string{badV4, badV6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := nonLoopbackTraces(tc.log); !slices.Equal(got, tc.want) {
				t.Fatalf("nonLoopbackTraces(%q) = %q, want %q", tc.log, got, tc.want)
			}
		})
	}
}
