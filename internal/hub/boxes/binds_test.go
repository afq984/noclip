package boxes

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
)

func TestBindMountList(t *testing.T) {
	u := testUnit(t)
	ctx, s := t.Context(), u.s
	s.Home = t.TempDir() // testUnit's is the runtime folder, which nothing may hold
	picker := NewFolderBrowser(u.db, s.Home, s.DataHome, s.ConfigHome, u.dir)
	work, other := t.TempDir(), t.TempDir()
	var told []hub.BindMount
	u.m.OnChange(func(b hub.Box) { told = b.BindMounts })
	rows := func(want ...hub.BindMount) {
		t.Helper()
		b, err := u.load(ctx, u.id)
		check(t, err)
		if got := bindRows(b); len(got) != len(want) || len(want) > 0 && !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}
	add := func(folder string, write bool) {
		t.Helper()
		_, err := u.m.AddBindMount(ctx, s, picker, u.id, folder, write)
		check(t, err)
	}

	add(work, false)
	add(other, false)
	add(work, true) // the same folder again changes what may be done there
	rows(hub.BindMount{Path: work, Write: true}, hub.BindMount{Path: other})
	if len(told) != 2 {
		t.Error("told", told)
	}
	// What no box may have is refused, and not listed.
	_, err := u.m.AddBindMount(ctx, s, picker, u.id, s.ConfigHome, false)
	if refused := (*FolderError)(nil); !errors.As(err, &refused) {
		t.Error("the hub's own folders:", err)
	}

	// One folder in another is refused, whichever comes first.
	nested := func(folder string) {
		t.Helper()
		_, err := u.m.AddBindMount(ctx, s, picker, u.id, folder, false)
		if refused := (*FolderError)(nil); !errors.As(err, &refused) || refused.Why != "nested" {
			t.Errorf("%s: %v", folder, err)
		}
	}
	check(t, os.Mkdir(work+"/in", 0700))
	nested(work + "/in")
	outer := t.TempDir()
	check(t, os.Mkdir(outer+"/child", 0700))
	add(outer+"/child", false)
	nested(outer)
	check(t, u.m.RemoveBindMount(ctx, s, u.id, outer+"/child"))

	// Under the home, the list says ~, and Remove takes that too.
	check(t, os.MkdirAll(s.Home+"/code", 0700))
	add("~/code", false)
	b, err := u.load(ctx, u.id)
	check(t, err)
	b.Home = s.Home
	if got := bindRows(b); len(got) != 3 || got[2].Path != "~/code" {
		t.Errorf("under the home: %+v", got)
	}
	check(t, u.m.RemoveBindMount(ctx, s, u.id, "~/code"))

	// A running box has what the report of its start says.
	u.up(t, "one", 1)
	rows(hub.BindMount{Path: work, Write: true, State: "next"}, hub.BindMount{Path: other, State: "next"})
	report := func(mounts ...launch.BindMount) {
		t.Helper()
		path := launch.BindReportPath(s.RuntimeDir, u.id)
		check(t, os.MkdirAll(path[:len(path)-len(u.id+".json")], 0700))
		data, err := json.Marshal(launch.BindReport{Mounts: mounts})
		check(t, err)
		check(t, os.WriteFile(path, data, 0600))
	}
	given := func(path string, write bool) launch.BindMount {
		return launch.BindMount{Bind: launch.Bind{Path: path, Write: write}, Given: true}
	}
	report(given(work, true), launch.BindMount{Bind: launch.Bind{Path: other}, Why: launch.FolderMissing})
	rows(hub.BindMount{Path: work, Write: true}, hub.BindMount{Path: other, State: "out", Why: "gone"})
	report(given(work, false), given(other, false))
	rows(hub.BindMount{Path: work, Write: true, State: "next"}, hub.BindMount{Path: other})
	check(t, u.m.RemoveBindMount(ctx, s, u.id, other))
	check(t, u.m.RemoveBindMount(ctx, s, u.id, other))
	rows(hub.BindMount{Path: work, Write: true, State: "next"}, hub.BindMount{Path: other, State: "removed"})
	check(t, os.WriteFile(launch.BindReportPath(s.RuntimeDir, u.id), []byte("{"), 0600))
	rows(hub.BindMount{Path: work, Write: true, State: "unknown"})

	// A full list takes no more.
	var full []launch.Bind
	for i := range launch.MaxBinds {
		full = append(full, launch.Bind{Path: "/full/" + string(rune('A'+i))})
	}
	check(t, launch.WriteBindMounts(s.ConfigHome, u.id, full))
	_, err = u.m.AddBindMount(ctx, s, picker, u.id, work, false)
	if refused := (*FolderError)(nil); !errors.As(err, &refused) || refused.Why != "too_many" {
		t.Error("a full list:", err)
	}

}

// A deleted box leaves no list behind.
func TestBindMountsDeleted(t *testing.T) {
	f, b, _ := deletionFixture(t)
	m := lockRoot(t, b.RuntimeDir)
	check(t, m.Attach(f.db))
	check(t, launch.WriteBindMounts(b.ConfigHome, b.ID, []launch.Bind{{Path: "/work"}}))
	check(t, m.Delete(b.ID, deletionSetup(b), false))
	waitDeleted(t, f, b.ID)
	if list, err := launch.ReadBindMounts(b.ConfigHome, b.ID); err != nil || len(list) != 0 {
		t.Error("the list is left:", list, err)
	}
}
