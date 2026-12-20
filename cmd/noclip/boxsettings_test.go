package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/afq984/noclip/internal/box/launch"
)

// hubEnv sets the hub's environment: HOME and these variables, with every
// other one the hub reads unset.
func hubEnv(t *testing.T, home string, env map[string]string) {
	t.Helper()
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR",
		"HERDR_SOCKET_PATH", "NOCLIP_AGENT_SOCK", "SSH_AUTH_SOCK", "GNUPGHOME"} {
		t.Setenv(k, env[k])
	}
	t.Setenv("HOME", home)
}

// sorted is the expected list: the paths in order, each once.
func sorted(paths ...string) []string { return slices.Compact(slices.Sorted(slices.Values(paths))) }

// A hub on a user's default folders, with a unix socket for the web.
func defaultServing() hubServing {
	cfg := defaults()
	cfg.Listen, cfg.Assets = "unix:/run/u/noclip/web.sock", "/srv/web"
	return hubServing{State: "/h/.local/state/noclip", Admin: "/run/u/noclip/admin.sock", Config: "/h/.config/noclip/noclip.toml",
		Exe: "/opt/noclip/noclip", Cwd: "/work", Cfg: cfg}
}

func TestBoxPaths(t *testing.T) {
	defaultList := []string{"/h/.config/systemd", "/h/.local/share/systemd", "/h/.config/environment.d",
		"/h/.config/noclip", "/h/.config/noclip/noclip.toml", "/run/u/noclip/admin.sock", "/run/u/noclip/web.sock",
		"/srv/web", "/opt/noclip/noclip", "/h/.local/bin/noclip", "/h/.config/herdr", "/h/.config/herdr/herdr.sock",
		"/run/u/noclip/agent.sock", "/h/.local/state/noclip/run/agent.sock", "/h/.gnupg", "/h/.cache/noclip", "/h/.local/share/noclip/box-staging"}
	run := map[string]string{"XDG_RUNTIME_DIR": "/run/u"}
	for _, tc := range []struct {
		name    string
		env     map[string]string
		change  func(*hubServing)
		state   string
		want    []string
		wantErr string
	}{
		{name: "default folders", env: run, want: defaultList},
		{name: "a hub with no runtime folder", change: func(h *hubServing) { h.Admin = "/h/.local/state/noclip/admin.sock" },
			want: []string{"/h/.config/systemd", "/h/.local/share/systemd", "/h/.config/environment.d",
				"/h/.config/noclip", "/h/.config/noclip/noclip.toml", "/h/.local/state/noclip/admin.sock", "/run/u/noclip/web.sock",
				"/srv/web", "/opt/noclip/noclip", "/h/.local/bin/noclip", "/h/.config/herdr", "/h/.config/herdr/herdr.sock",
				"/h/.local/state/noclip/run/agent.sock", "/h/.gnupg", "/h/.cache/noclip", "/h/.local/share/noclip/box-staging"}},
		{name: "every folder moved", state: "/data/hub-state",
			env: map[string]string{"XDG_CONFIG_HOME": "/c", "XDG_STATE_HOME": "/st", "XDG_RUNTIME_DIR": "/r", "HERDR_SOCKET_PATH": "/hs/herdr.sock",
				"SSH_AUTH_SOCK": "/ssh/agent", "GNUPGHOME": "/gpg", "XDG_DATA_HOME": "/d"},
			change: func(h *hubServing) {
				h.State, h.Admin, h.Config, h.Cfg.Coordinator = "/data/hub-state", "/r/a", "/etc/hub.toml", "/opt/coord"
			},
			want: []string{"/c/systemd", "/d/systemd", "/c/environment.d",
				"/c/noclip", "/etc/hub.toml", "/r/a", "/run/u/noclip/web.sock", "/srv/web", "/opt/noclip/noclip", "/h/.local/bin/noclip",
				"/opt/coord", "/c/herdr", "/hs/herdr.sock", "/r/noclip/agent.sock", "/st/noclip/run/agent.sock", "/ssh/agent", "/gpg", "/h/.cache/noclip", "/d/noclip/box-staging"}},
		{name: "paths with spaces and newlines", env: map[string]string{"XDG_RUNTIME_DIR": "/run/u v", "SSH_AUTH_SOCK": "/s s/a\nb"},
			change: func(h *hubServing) { h.Cfg.Assets = "/srv/my web" },
			want: sorted("/h/.config/systemd", "/h/.local/share/systemd", "/h/.config/environment.d",
				"/h/.config/noclip", "/h/.config/noclip/noclip.toml", "/run/u/noclip/admin.sock", "/run/u/noclip/web.sock", "/srv/my web",
				"/opt/noclip/noclip", "/h/.local/bin/noclip", "/h/.config/herdr", "/h/.config/herdr/herdr.sock", "/run/u v/noclip/agent.sock",
				"/h/.local/state/noclip/run/agent.sock", "/s s/a\nb", "/h/.gnupg", "/h/.cache/noclip", "/h/.local/share/noclip/box-staging")},
		{name: "agent socket override", env: map[string]string{"XDG_RUNTIME_DIR": "/run/u", "NOCLIP_AGENT_SOCK": "/x/agent.sock"},
			want: append(slices.DeleteFunc(slices.Clone(defaultList), func(p string) bool { return strings.HasSuffix(p, "/agent.sock") }), "/x/agent.sock")},
		{name: "headless", env: run, change: func(h *hubServing) { h.Headless = true; h.Cfg.Listen = "127.0.0.1:1" },
			want: slices.DeleteFunc(slices.Clone(defaultList), func(p string) bool { return p == "/run/u/noclip/web.sock" || p == "/srv/web" })},
		{name: "relative paths", env: run, change: func(h *hubServing) {
			h.Config, h.Cfg.Assets, h.Cfg.Coordinator = "conf/noclip.toml", "./web", "bin/coord"
		}, want: append(slices.DeleteFunc(slices.Clone(defaultList), func(p string) bool { return p == "/srv/web" || strings.HasSuffix(p, "/noclip.toml") }),
			"/work/conf/noclip.toml", "/work/web", "/work/bin/coord")},
		{name: "a path that is the state folder", env: run, change: func(h *hubServing) { h.Cfg.Assets = h.State },
			want: slices.DeleteFunc(slices.Clone(defaultList), func(p string) bool { return p == "/srv/web" })},
		{name: "coordinator override keeps the cache", env: run, change: func(h *hubServing) { h.Cfg.Coordinator = "/opt/coord" },
			want: append(slices.Clone(defaultList), "/opt/coord")},
		{name: "working folder with ..", env: run, change: func(h *hubServing) { h.Cwd, h.Cfg.Assets = "/r/link/..", "web" }, wantErr: ".. part"},
		{name: "abstract admin socket", env: run, change: func(h *hubServing) { h.Admin = "@admin" }, wantErr: "abstract"},
		{name: "abstract herdr socket flag", env: run, change: func(h *hubServing) { h.Cfg.CoordinatorArgs = []string{"--herdr-socket=@sessions"} }, wantErr: "abstract"},
		{name: "abstract herdr socket flag, separate", env: run, change: func(h *hubServing) { h.Cfg.CoordinatorArgs = []string{"--herdr-socket", "@s"} }, wantErr: "abstract"},
		{name: "abstract HERDR_SOCKET_PATH", env: map[string]string{"XDG_RUNTIME_DIR": "/run/u", "HERDR_SOCKET_PATH": "@h"}, wantErr: "abstract"},
		{name: "abstract agent socket", env: map[string]string{"XDG_RUNTIME_DIR": "/run/u", "NOCLIP_AGENT_SOCK": "@a"}, wantErr: "abstract"},
		{name: "abstract SSH_AUTH_SOCK", env: map[string]string{"XDG_RUNTIME_DIR": "/run/u", "SSH_AUTH_SOCK": "@s"}, wantErr: "abstract"},
		{name: "tcp listen", env: run, change: func(h *hubServing) { h.Cfg.Listen = "127.0.0.1:8787" }, wantErr: "unix: socket"},
		{name: "empty unix listen", env: run, change: func(h *hubServing) { h.Cfg.Listen = "unix:" }, wantErr: "must be absolute"},
		{name: "abstract unix listen", env: run, change: func(h *hubServing) { h.Cfg.Listen = "unix:@http" }, wantErr: "must be absolute"},
		{name: "relative unix listen", env: run, change: func(h *hubServing) { h.Cfg.Listen = "unix:web.sock" }, wantErr: "must be absolute"},
		{name: "relative path with ..", env: run, change: func(h *hubServing) { h.Cfg.Assets = "web/../x" }, wantErr: ".. part"},
		{name: "absolute path with ..", env: run, change: func(h *hubServing) { h.Admin = "/run/u/link/../a.sock" }, wantErr: ".. part"},
		{name: ".. in the environment", env: map[string]string{"XDG_RUNTIME_DIR": "/run/u", "SSH_AUTH_SOCK": "/a/../b"}, wantErr: ".. part"},
		{name: "NUL", env: run, change: func(h *hubServing) { h.Config = "/a\x00b" }, wantErr: "not a usable path"},
		{name: "invalid UTF-8", env: run, change: func(h *hubServing) { h.Cfg.Assets = "/a\xffb" }, wantErr: "not a usable path"},
		{name: "relative working folder", env: run, change: func(h *hubServing) { h.Cwd = "work" }, wantErr: "working folder"},
		{name: "state inside the configuration folder", env: run, change: func(h *hubServing) { h.State = "/h/.config/noclip/state" }, wantErr: "inside protected /h/.config/noclip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hubEnv(t, "/h", tc.env)
			h := defaultServing()
			if tc.change != nil {
				tc.change(&h)
			}
			state, protect, err := h.boxPaths()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if want := cmpState(tc.state, h); state != want {
				t.Errorf("state = %q, want %q", state, want)
			}
			if want := sorted(tc.want...); !slices.Equal(protect, want) {
				t.Errorf("protect =\n%q\nwant\n%q", protect, want)
			}
		})
	}
}

func cmpState(want string, h hubServing) string {
	if want != "" {
		return want
	}
	return h.State
}

// The local coordinator's own flags choose its herdr socket, in both flag
// forms and with the coordinator's precedence; the sockets the environment
// names are protected as well.
func TestBoxPathsHerdr(t *testing.T) {
	env := map[string]string{"XDG_RUNTIME_DIR": "/run/u", "XDG_CONFIG_HOME": "/c", "HERDR_SOCKET_PATH": "/pane/herdr.sock"}
	for _, tc := range []struct {
		args    []string
		want    string
		wantErr bool
	}{
		{nil, "/pane/herdr.sock", false},
		{[]string{"--herdr-socket", "/s/a"}, "/s/a", false},
		{[]string{"--herdr-socket=/s/a"}, "/s/a", false},
		{[]string{"-herdr-socket=/s/a"}, "/s/a", false},
		{[]string{"--herdr-socket=/s/a", "--herdr-socket", "/s/b"}, "/s/b", false},
		{[]string{"--herdr-session", "work"}, "/c/herdr/sessions/work/herdr.sock", false},
		{[]string{"--herdr-session=work"}, "/c/herdr/sessions/work/herdr.sock", false},
		{[]string{"--herdr-session=work", "--herdr-socket=/s/a"}, "/s/a", false},
		{[]string{"--herdr-socket=/s/a", "--herdr-session=work"}, "/s/a", false},
		{[]string{"--herdr-socket=rel/h.sock"}, "/work/rel/h.sock", false},
		{[]string{"--herdr-socket=./@s"}, "/work/@s", false},
		{[]string{"--herdr-socket=@sessions"}, "", true},
		{[]string{"--herdr-socket", "@sessions"}, "", true},
		{[]string{"--herdr-session=a/b"}, "", true},
		{[]string{"--herdr-session=.."}, "", true},
		{[]string{"--bogus"}, "", true},
	} {
		hubEnv(t, "/h", env)
		h := defaultServing()
		h.Cfg.CoordinatorArgs = tc.args
		_, protect, err := h.boxPaths()
		if tc.wantErr != (err != nil) {
			t.Errorf("%q: err = %v", tc.args, err)
		}
		if err == nil && (!slices.Contains(protect, tc.want) || !slices.Contains(protect, "/pane/herdr.sock") || !slices.Contains(protect, "/c/herdr")) {
			t.Errorf("%q: protect = %q, want %s, /pane/herdr.sock and /c/herdr", tc.args, protect, tc.want)
		}
	}
}

func readFileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode()
}

func TestPublishBoxSettings(t *testing.T) {
	config := t.TempDir()
	// Lists that are nil are written, and read back, as empty arrays.
	want := launch.Settings{Program: "noclip-box-1", Harnesses: []string{}, Picks: []string{}, State: "/s/noclip", Protect: []string{}}
	if err := publishBoxSettings(config, "b1", launch.Settings{Program: "noclip-box-1", State: "/s/noclip"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(config + "/noclip/boxes/b1.json")
	if err != nil || !bytes.Equal(raw, []byte(`{"program":"noclip-box-1","harnesses":[],"picks":[],"state":"/s/noclip","protect":[]}`)) {
		t.Errorf("file = %s, %v", raw, err)
	}
	if got, err := launch.ReadSettings(config, "b1"); err != nil || !slices.Equal(got.Protect, want.Protect) {
		t.Errorf("read = %+v, %v", got, err)
	}
	if m := readFileMode(t, config+"/noclip/boxes"); m.Perm() != 0700 || !m.IsDir() {
		t.Errorf("folder mode = %v", m)
	}
	if m := readFileMode(t, config+"/noclip/boxes/b1.json"); m.Perm() != 0600 || !m.IsRegular() {
		t.Errorf("file mode = %v", m)
	}
	// Every field the hub computed comes back, and a second write replaces.
	next := launch.Settings{Program: "noclip-box-2", Harnesses: []string{"claude", "codex"}, Picks: []string{}, State: "/s two/noclip", Protect: []string{"/a b", "/c\nd"}}
	if err := publishBoxSettings(config, "b1", next); err != nil {
		t.Fatal(err)
	}
	if got, err := launch.ReadSettings(config, "b1"); err != nil || !slices.Equal(got.Protect, next.Protect) || got.Program != next.Program ||
		!slices.Equal(got.Harnesses, next.Harnesses) || got.State != next.State {
		t.Errorf("read = %+v, %v", got, err)
	}
	if entries, _ := os.ReadDir(config + "/noclip/boxes"); len(entries) != 1 {
		t.Errorf("the folder holds %v", entries)
	}
}

// A box that is running keeps launching from a complete file while the hub
// republishes: a reader sees the old settings or the new, never a mix.
func TestPublishBoxSettingsAtomic(t *testing.T) {
	config := t.TempDir()
	a := launch.Settings{Program: "a", Harnesses: []string{}, Picks: []string{}, State: "/s", Protect: slices.Repeat([]string{"/x"}, 4000)}
	b := launch.Settings{Program: "b", Harnesses: []string{}, Picks: []string{}, State: "/s", Protect: slices.Repeat([]string{"/y"}, 4000)}
	if err := publishBoxSettings(config, "b1", a); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				got, err := launch.ReadSettings(config, "b1")
				if err != nil || got.Program == "a" && got.Protect[3999] != "/x" || got.Program == "b" && got.Protect[3999] != "/y" || len(got.Protect) != 4000 {
					t.Errorf("read = %v, %v", got.Program, err)
					return
				}
			}
		})
	}
	for i := range 200 {
		if err := publishBoxSettings(config, "b1", []launch.Settings{a, b}[i%2]); err != nil {
			t.Error(err)
			break
		}
	}
	close(stop)
	readers.Wait()
}

func TestPublishBoxSettingsRefusals(t *testing.T) {
	ok := launch.Settings{Program: "p", State: "/s"}
	for what, tc := range map[string]struct {
		id  string
		set func(t *testing.T, config string)
		s   launch.Settings
	}{
		"boxes is a link": {"b1", func(t *testing.T, c string) {
			os.Remove(c + "/noclip/boxes")
			os.Symlink(c+"/elsewhere", c+"/noclip/boxes")
		}, ok},
		"boxes is open":    {"b1", func(t *testing.T, c string) { os.Chmod(c+"/noclip/boxes", 0755) }, ok},
		"noclip is a link": {"b1", func(t *testing.T, c string) { os.RemoveAll(c + "/noclip"); os.Symlink(c+"/elsewhere", c+"/noclip") }, ok},
		"noclip is open":   {"b1", func(t *testing.T, c string) { os.Chmod(c+"/noclip", 0777) }, ok},
		"file is a link":   {"b1", func(t *testing.T, c string) { os.Symlink(c+"/elsewhere/f", c+"/noclip/boxes/b1.json") }, ok},
		"file is readable": {"b1", func(t *testing.T, c string) {
			p := c + "/noclip/boxes/b1.json"
			if err := os.WriteFile(p, []byte("{}"), 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p, 0644); err != nil { // the mode above is cut by the umask
				t.Fatal(err)
			}
		}, ok},
		"file is a folder":   {"b1", func(t *testing.T, c string) { os.Mkdir(c+"/noclip/boxes/b1.json", 0700) }, ok},
		"bad id":             {"../b1", func(*testing.T, string) {}, ok},
		"settings too large": {"b1", func(*testing.T, string) {}, launch.Settings{Program: "p", State: "/s", Protect: []string{strings.Repeat("/x", 1<<20)}}},
		"a pick, not yet":    {"b1", func(*testing.T, string) {}, launch.Settings{Program: "p", State: "/s", Picks: []string{"/src"}}},
	} {
		t.Run(what, func(t *testing.T) {
			config := t.TempDir()
			os.MkdirAll(config+"/elsewhere", 0700)
			os.MkdirAll(config+"/noclip/boxes", 0700)
			tc.set(t, config)
			list := func() (out []string) {
				entries, _ := os.ReadDir(config + "/noclip/boxes")
				for _, e := range entries {
					out = append(out, e.Name())
				}
				return out
			}
			before := list()
			if err := publishBoxSettings(config, tc.id, tc.s); err == nil {
				t.Error("published")
			}
			if entries := names(t, config+"/elsewhere"); len(entries) != 0 {
				t.Errorf("a link was followed: %v", entries)
			}
			if after := list(); !slices.Equal(before, after) {
				t.Errorf("the folder held %v and now holds %v", before, after)
			}
		})
	}
	if err := publishBoxSettings("relative", "b1", ok); err == nil {
		t.Error("a relative configuration home was accepted")
	}
}

// protectedMoves puts one path the hub uses where a box's mount would reach
// it, p, by the setting, flag or variable that names it, and returns the path
// the launcher must refuse for it.
var protectedMoves = map[string]func(h *hubServing, env map[string]string, p, home string) string{
	"configuration file": func(h *hubServing, _ map[string]string, p, home string) string { h.Config = p; return p },
	"admin socket":       func(h *hubServing, _ map[string]string, p, home string) string { h.Admin = p; return p },
	"web socket":         func(h *hubServing, _ map[string]string, p, home string) string { h.Cfg.Listen = "unix:" + p; return p },
	"assets folder":      func(h *hubServing, _ map[string]string, p, home string) string { h.Cfg.Assets = p; return p },
	"hub executable":     func(h *hubServing, _ map[string]string, p, home string) string { h.Exe = p; return p },
	"coordinator":        func(h *hubServing, _ map[string]string, p, home string) string { h.Cfg.Coordinator = p; return p },
	"herdr socket flag": func(h *hubServing, _ map[string]string, p, home string) string {
		h.Cfg.CoordinatorArgs = []string{"--herdr-socket", p}
		return p
	},
	"herdr socket flag with =": func(h *hubServing, _ map[string]string, p, home string) string {
		h.Cfg.CoordinatorArgs = []string{"--herdr-socket=" + p}
		return p
	},
	"HERDR_SOCKET_PATH": func(_ *hubServing, env map[string]string, p, home string) string {
		env["HERDR_SOCKET_PATH"] = p
		return p
	},
	"NOCLIP_AGENT_SOCK": func(_ *hubServing, env map[string]string, p, home string) string {
		env["NOCLIP_AGENT_SOCK"] = p
		return p
	},
	"state-home agent socket": func(_ *hubServing, env map[string]string, p, home string) string {
		env["XDG_STATE_HOME"] = p
		return p + "/noclip/run/agent.sock"
	},
	"SSH_AUTH_SOCK": func(_ *hubServing, env map[string]string, p, home string) string { env["SSH_AUTH_SOCK"] = p; return p },
	"coordinator cache (a link)": func(_ *hubServing, _ map[string]string, p, home string) string {
		os.MkdirAll(home, 0700)
		os.Symlink(p, home+"/.cache")
		return p + "/noclip"
	},
	"GNUPGHOME":    func(_ *hubServing, env map[string]string, p, home string) string { env["GNUPGHOME"] = p; return p },
	"state folder": func(h *hubServing, _ map[string]string, p, home string) string { h.State = p; return p },
}

// The hub's writer and the launcher agree: with each path the hub uses, in
// turn, inside the box-programs folder (a mount source), absent socket
// included, the launcher refuses the box for that path; with the path
// elsewhere it prepares it.
func TestBoxSettingsLauncher(t *testing.T) {
	for what, move := range protectedMoves {
		for _, inside := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s inside=%v", what, inside), func(t *testing.T) {
				root := t.TempDir()
				home, run := root+"/home", root+"/run"
				os.MkdirAll(home, 0700)
				os.Mkdir(run, 0700)
				data := home + "/.local/share"
				os.MkdirAll(data, 0700)
				os.MkdirAll(home+"/.config", 0700)
				program, err := installBoxProgram(data, []byte("a program"))
				if err != nil {
					t.Fatal(err)
				}
				env := map[string]string{"XDG_RUNTIME_DIR": run}
				h := defaultServing()
				h.State, h.Admin, h.Config = home+"/.local/state/noclip", run+"/noclip/admin.sock", home+"/.config/noclip/noclip.toml"
				h.Cwd, h.Cfg.Listen, h.Cfg.Assets = root, "unix:"+run+"/noclip/web.sock", root+"/web"
				p := data + "/noclip/box-programs/moved"
				if !inside {
					p = root + "/elsewhere/moved"
				}
				reaches := move(&h, env, p, home)
				hubEnv(t, home, env)
				state, protect, err := h.boxPaths()
				if err != nil {
					t.Fatal(err)
				}
				if err := publishBoxSettings(home+"/.config", "b1", launch.Settings{Program: program, State: state, Protect: protect}); err != nil {
					t.Fatal(err)
				}
				launcherEnv := map[string]string{"HOME": home, "XDG_RUNTIME_DIR": run}
				c, err := boxConfig([]string{"start", "b1"}, func(k string) string { return launcherEnv[k] })
				if err != nil {
					t.Fatal(err)
				}
				_, fds, err := launch.Prepare(c)
				for _, fd := range fds {
					unix.Close(fd)
				}
				switch {
				case inside && (err == nil || !strings.Contains(err.Error(), "would reach protected "+reaches)):
					t.Errorf("Prepare = %v, want a refusal for %s", err, reaches)
				case !inside && err != nil:
					t.Errorf("Prepare = %v", err)
				}
			})
		}
	}
}

// The settings folder is inside the configuration folder the hub protects, so
// a box can't reach the settings of any box.
func TestBoxSettingsAreProtected(t *testing.T) {
	hubEnv(t, "/h", map[string]string{"XDG_RUNTIME_DIR": "/run/u", "XDG_CONFIG_HOME": "/c"})
	_, protect, err := defaultServing().boxPaths()
	if err != nil || !slices.Contains(protect, "/c/noclip") {
		t.Errorf("protect = %q, %v", protect, err)
	}
}

// The configuration home is taken as the launcher's reader takes it, a clean
// absolute path: with another one the hub could replace a settings file the
// launcher then refuses to read, or write below another folder than the
// launcher reads. Nothing is touched when it is refused.
func TestPublishBoxSettingsRoots(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(root+"/a/b", 0700)
	os.Symlink("a/b", root+"/link")
	t.Chdir(root)
	old := launch.Settings{Program: "old", State: "/s"}
	if err := publishBoxSettings(root+"/a", "b1", old); err != nil {
		t.Fatal(err)
	}
	for _, config := range []string{"a", ".", root + "/link/..", root + "/a/../a", root + "/a/"} {
		if err := publishBoxSettings(config, "b1", launch.Settings{Program: "new", State: "/s"}); err == nil {
			t.Errorf("root %q accepted", config)
		}
	}
	if got, err := launch.ReadSettings(root+"/a", "b1"); err != nil || got.Program != "old" {
		t.Errorf("the settings changed: %v, %v", got, err)
	}
	if got := names(t, root+"/a/noclip/boxes"); !slices.Equal(got, []string{"b1.json"}) {
		t.Errorf("the folder holds %v", got)
	}
	if got := names(t, root+"/a/b"); len(got) != 0 {
		t.Errorf("a link's folder holds %v", got)
	}
}

// The folders made for the first settings are synced up the chain, and a
// failed sync is an error.
func TestPublishBoxSettingsSyncs(t *testing.T) {
	config := t.TempDir()
	synced := watchSyncs(t)
	if err := publishBoxSettings(config, "b1", launch.Settings{Program: "p", State: "/s"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{config, config + "/noclip", config + "/noclip/boxes"} {
		if !slices.Contains(*synced, want) {
			t.Errorf("%s was not synced; synced %q", want, *synced)
		}
	}
	// A failed sync of any folder fails the write, before or after the rename.
	// After it the complete file is visible, and a retry on the same root
	// succeeds, syncing the chain again, and leaves only that file.
	s := launch.Settings{Program: "p", Harnesses: []string{}, Picks: []string{}, State: "/s", Protect: []string{}}
	before, after := 0, 0
	for i := range 6 {
		config := t.TempDir()
		calls, real := 0, syncDir
		syncDir = func(fd int) error {
			if calls++; calls == i+1 {
				return unix.EIO
			}
			return real(fd)
		}
		fds := openFDs(t)
		renamed := false
		beforeRename = func() error { renamed = true; return nil }
		err := publishBoxSettings(config, "b1", s)
		beforeRename = func() error { return nil }
		syncDir = real
		if (calls > i) != (err != nil) {
			t.Errorf("sync %d of %d failed: err = %v", i+1, calls, err)
		}
		if after := openFDs(t); after != fds {
			t.Errorf("sync %d: %d descriptors open, were %d", i+1, after, fds)
		}
		// A failure before the rename publishes nothing; after it, the
		// complete settings are visible.
		if err != nil {
			if !renamed {
				before++
				if _, lerr := os.Lstat(config + "/noclip/boxes/b1.json"); lerr == nil {
					t.Errorf("sync %d: b1.json is visible before the rename", i+1)
				} else if !os.IsNotExist(lerr) {
					t.Errorf("sync %d: b1.json: %v", i+1, lerr)
				}
			} else {
				after++
				if got, rerr := launch.ReadSettings(config, "b1"); rerr != nil || !reflect.DeepEqual(got, s) {
					t.Errorf("sync %d: published settings = %+v, %v", i+1, got, rerr)
				}
			}
		}
		*synced = nil
		if err := publishBoxSettings(config, "b1", s); err != nil || !slices.Contains(*synced, config) || !slices.Contains(*synced, config+"/noclip") {
			t.Errorf("sync %d: retry = %v; synced %q", i+1, err, *synced)
		}
		if got := names(t, config+"/noclip/boxes"); !slices.Equal(got, []string{"b1.json"}) {
			t.Errorf("sync %d: the folder holds %v", i+1, got)
		}
	}
	if before == 0 || after == 0 {
		t.Fatalf("sync loop never failed before or after the rename: before = %d, after = %d", before, after)
	}

	// A folder visible at the first open is synced into too.
	config = t.TempDir()
	os.MkdirAll(config+"/noclip/boxes", 0700)
	*synced = nil
	if err := publishBoxSettings(config, "b1", s); err != nil || !slices.Contains(*synced, config) || !slices.Contains(*synced, config+"/noclip") {
		t.Errorf("visible folders: %v; synced %q", err, *synced)
	}
}

// Replacing settings is interrupted before the rename: until then readers get
// the whole old file and the folder holds it and the staged file only, and
// afterwards the old file is still there, alone.
func TestPublishBoxSettingsInterrupted(t *testing.T) {
	config := t.TempDir()
	old := launch.Settings{Program: "old", Harnesses: []string{}, Picks: []string{}, State: "/s", Protect: []string{"/p"}}
	if err := publishBoxSettings(config, "b1", old); err != nil {
		t.Fatal(err)
	}
	paused := 0
	beforeRename = func() error {
		paused++
		if got, err := launch.ReadSettings(config, "b1"); err != nil || !reflect.DeepEqual(got, old) {
			t.Errorf("while writing, a reader got %+v, %v", got, err)
		}
		if got := names(t, config+"/noclip/boxes"); len(got) != 2 || got[1] != "b1.json" || !strings.HasPrefix(got[0], ".tmp-") {
			t.Errorf("while writing, the folder holds %v", got)
		}
		return errors.New("interrupted")
	}
	t.Cleanup(func() { beforeRename = func() error { return nil } })
	if err := publishBoxSettings(config, "b1", launch.Settings{Program: "new", State: "/s"}); err == nil || paused != 1 {
		t.Fatalf("err = %v after %d pauses", err, paused)
	}
	if got, err := launch.ReadSettings(config, "b1"); err != nil || !reflect.DeepEqual(got, old) {
		t.Errorf("after the interruption: %+v, %v", got, err)
	}
	if got := names(t, config+"/noclip/boxes"); !slices.Equal(got, []string{"b1.json"}) {
		t.Errorf("after the interruption the folder holds %v", got)
	}
}

// The staging folder is protected, so a bind mount of it, here at a harness's
// versions folder, is refused: staging holds partial files and crash
// leftovers, which no box may ever see. Without it in the settings the same
// box is prepared, which shows the alias is otherwise valid.
func TestBoxSettingsStagingAlias(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	root := t.TempDir()
	home, run := root+"/home", root+"/run"
	data := home + "/.local/share"
	os.MkdirAll(data, 0700)
	os.MkdirAll(home+"/.config", 0700)
	os.Mkdir(run, 0700)
	program, err := installBoxProgram(data, []byte("a program"))
	if err != nil {
		t.Fatal(err)
	}
	staging := data + "/noclip/box-staging"
	versions := home + "/.local/share/claude/versions"
	if err := os.MkdirAll(versions, 0700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{staging + "/1.0", versions + "/1.0"} {
		if err := os.WriteFile(p, []byte("harness\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(home+"/.local/bin", 0700)
	if err := os.Symlink("../share/claude/versions/1.0", home+"/.local/bin/claude"); err != nil {
		t.Fatal(err)
	}
	bind(t, staging, versions)
	hubEnv(t, home, map[string]string{"XDG_RUNTIME_DIR": run})
	h := defaultServing()
	h.State, h.Admin, h.Config = home+"/.local/state/noclip", run+"/noclip/admin.sock", home+"/.config/noclip/noclip.toml"
	h.Cwd, h.Cfg.Listen, h.Cfg.Assets = root, "unix:"+run+"/noclip/web.sock", root+"/web"
	state, protect, err := h.boxPaths()
	if err != nil {
		t.Fatal(err)
	}
	launcherEnv := map[string]string{"HOME": home, "XDG_RUNTIME_DIR": run}
	prepare := func(protect []string) error {
		s := launch.Settings{Program: program, Harnesses: []string{"claude"}, State: state, Protect: protect}
		if err := publishBoxSettings(home+"/.config", "b1", s); err != nil {
			t.Fatal(err)
		}
		c, err := boxConfig([]string{"start", "b1"}, func(k string) string { return launcherEnv[k] })
		if err != nil {
			t.Fatal(err)
		}
		_, fds, err := launch.Prepare(c)
		for _, fd := range fds {
			unix.Close(fd)
		}
		return err
	}
	if err := prepare(slices.DeleteFunc(slices.Clone(protect), func(p string) bool { return p == staging })); err != nil {
		t.Fatalf("without the staging folder protected: %v", err)
	}
	if err := prepare(protect); err == nil || !strings.Contains(err.Error(), "protected "+staging+" through its filesystem") {
		t.Errorf("with it protected: %v", err)
	}
}
