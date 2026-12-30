package boxes

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
)

// A box has a harness that is added from its next start on, also after a hub's restart or update. Until
// then it can be taken back.
func TestSetHarness(t *testing.T) {
	u := testUnit(t)
	u.alone()
	set := func(name string, on bool) {
		t.Helper()
		check(t, u.m.SetHarness(t.Context(), u.s, u.id, name, on))
	}
	lists := func(added ...string) {
		t.Helper()
		v, err := u.view(t.Context(), u.id, nil)
		check(t, err)
		if !slices.Equal(v.Harnesses, []string{"agy", "codex"}) || !slices.Equal(v.AddedHarnesses, added) {
			t.Errorf("lists %q and then %q, want %q", v.Harnesses, v.AddedHarnesses, added)
		}
	}
	lists()
	set("claude", true)
	lists("claude")
	set("claude", false)
	set("claude", false)
	lists()
	u.up(t, "one", 3)
	set("claude", true)
	set("claude", true)
	lists("claude")
	if s, err := launch.ReadSettings(u.s.ConfigHome, u.id); err != nil || slices.Contains(s.Harnesses, "claude") {
		t.Error("the running box's settings:", s, err)
	}
	u.want(t, u.id, "running", 4, 3, testInstance("one"))
	set("claude", false)
	lists()
	set("claude", true)
	u.restart(t)
	lists("claude")
	check(t, u.set(t.Context(), false))
	lists("claude")
	u.s.Settings.Program = "v2"
	u.up(t, "two", 7)
	s, err := launch.ReadSettings(u.s.ConfigHome, u.id)
	if check(t, err); !slices.Equal(s.Harnesses, []string{"agy", "codex", "claude"}) || s.Program != "v2" {
		t.Error("starts with", s)
	}
	v, err := u.view(t.Context(), u.id, nil)
	if check(t, err); !slices.Equal(v.Harnesses, s.Harnesses) || v.AddedHarnesses != nil {
		t.Errorf("lists %q and then %q", v.Harnesses, v.AddedHarnesses)
	}
	for _, name := range []string{"claude", "codex"} {
		if err := u.m.SetHarness(t.Context(), u.s, u.id, name, false); err != errStale {
			t.Errorf("takes back %s, which it runs with: %v", name, err)
		}
	}

	if err := u.m.SetHarness(t.Context(), u.s, u.id, "other", true); err == nil {
		t.Error("one that noclip doesn't know")
	}
	host := u.s
	host.Unboxed = true
	for _, s := range []struct {
		Setup
		id string
	}{{host, u.id}, {u.s, launch.HostID}} {
		if err := u.m.SetHarness(context.Background(), s.Setup, s.id, "claude", true); err != errStale {
			t.Error("to the host:", err)
		}
	}
}

// The login of a harness that was added is copied at the box's first start with it, and only then: the
// box can have a login of its own after that.
func TestAddedLogin(t *testing.T) {
	for _, tc := range []struct{ name, login, want string }{{"there", `"made-up"`, LoginCopied}, {"none", "", LoginNone}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFleet(t, 1)
			id, home := f.ids[0], t.TempDir()
			program := filepath.Join(t.TempDir(), "box")
			check(t, os.WriteFile(program, []byte("#!/bin/sh\nHOME="+home+" exec "+f.program+` "$@"`+"\n"), 0700))
			f.program = program
			onHost, inBox := filepath.Join(f.s.Home, ".claude/.credentials.json"), filepath.Join(home, ".claude/.credentials.json")
			check(t, os.MkdirAll(filepath.Dir(onHost), 0700))
			if tc.login != "" {
				check(t, os.WriteFile(onHost, []byte(tc.login), 0600))
			}
			check(t, f.m.SetRunning(t.Context(), id, f.s, true))
			f.opened(t, id)
			check(t, f.m.SetHarness(t.Context(), f.s, id, "claude", true))
			shows := func(what string, ok func(hub.Box) bool) {
				t.Helper()
				var b hub.Box
				defer func() {
					if t.Failed() {
						data, _ := json.Marshal(b)
						t.Logf("the app reads %s", data)
					}
				}()
				until(t, what, func() bool {
					f.mu.Lock()
					defer f.mu.Unlock()
					b = f.last[id]
					return ok(b)
				})
			}
			shows("the harness from the next start", func(b hub.Box) bool { return slices.Equal(b.AddedHarnesses, []string{"claude"}) })
			tried := func() (at int64) {
				t.Helper()
				check(t, f.db.DB.QueryRow("SELECT coalesce(max(copied_at),-1) FROM login_copies WHERE box=?", id).Scan(&at))
				return at
			}
			f.m.firstLogins(t.Context(), f.s, id) // as after a hub's restart
			if tried() != -1 {
				t.Error("a login was copied before the box had its harness")
			}
			again := func() {
				t.Helper()
				check(t, f.m.SetRunning(t.Context(), id, f.s, false))
				if v, err := f.view(t.Context(), id, nil); err != nil || (v.AddedHarnesses == nil) != (tried() != -1) {
					t.Errorf("stopped, it has %q and then %q, %v", v.Harnesses, v.AddedHarnesses, err)
				}
				check(t, f.m.SetRunning(t.Context(), id, f.s, true))
				f.opened(t, id)
			}
			again()
			shows("what came of the copy", func(b hub.Box) bool {
				copied, was := b.LoginCopied["claude"]
				return slices.Contains(b.Harnesses, "claude") && b.AddedHarnesses == nil && was == (copied > 0) &&
					was == (tc.want == LoginCopied) && (was || b.NoLogin["claude"] == tc.want)
			})
			got, err := os.ReadFile(inBox)
			if string(got) != tc.login || (err == nil) != (tc.login != "") {
				t.Errorf("the box has %q, %v", got, err)
			}
			at := tried()

			// Its own login stays, whatever Host has by then.
			check(t, os.MkdirAll(filepath.Dir(inBox), 0700))
			check(t, os.WriteFile(inBox, []byte("its own"), 0600))
			check(t, os.WriteFile(onHost, []byte(`"newer"`), 0600))
			again()
			f.hub(t)
			f.opened(t, id)
			// The harnesses of the box are looked at in the background as it opens.
			f.m.firstLogins(t.Context(), f.s, id)
			if got, err := os.ReadFile(inBox); string(got) != "its own" || err != nil || tried() != at {
				t.Errorf("the box has %q, %v, copied at %d, was %d", got, err, tried(), at)
			}
			if tc.want != LoginCopied {
				shows("an unconfirmed first copy after reconnect", func(b hub.Box) bool { return b.NoLogin["claude"] == LoginUnknown })
			}
			if got, err := f.m.CopyLogins(t.Context(), f.s, id, []string{"claude"}); err != nil || got["claude"] != LoginCopied {
				t.Fatal(got, err)
			}
			shows("the copy the user asked for", func(b hub.Box) bool { return b.LoginCopied["claude"] > at && len(b.NoLogin) == 0 })
		})
	}
}
