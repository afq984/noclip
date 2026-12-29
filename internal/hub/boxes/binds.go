package boxes

// A box's list of bind mounts: the user's edits of it, and how the app is shown
// it. A change reaches a running box at its next start.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"golang.org/x/sys/unix"
)

// BindRules are the launcher's rules as the hub knows them, to refuse a folder
// when it is chosen. The launcher's own check at a start is the one that holds.
func (s Setup) BindRules() BindRules {
	gnupg := os.Getenv("GNUPGHOME")
	if gnupg == "" {
		gnupg = filepath.Join(s.Home, ".gnupg")
	}
	keys := []string{gnupg}
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		keys = append(keys, sock)
	}
	return BindRules{launch.Config{Home: s.Home, Runtime: s.RuntimeDir,
		Data: filepath.Join(s.DataHome, "noclip"), State: s.Settings.State,
		Protected:  append([]string{filepath.Join(s.ConfigHome, "noclip")}, s.Settings.Protect...),
		BindExempt: launch.BindExemptions(s.ConfigHome, s.DataHome)}, keys}
}

// bindDir is where the bind mounts are in a box. Only a test has another.
var bindDir = launch.BindDir

// AddBindMount gives box id the folder from its next start on. A folder that
// it already has gets the new write.
func (m *Manager) AddBindMount(ctx context.Context, s Setup, picker *FolderBrowser, id, folder string, write bool) (BindFolder, error) {
	got, err := picker.CheckBind(ctx, s.BindRules(), folder)
	if err != nil {
		return got, err
	}
	bind := launch.Bind{Path: got.Path, Write: write, Keys: got.Keys}
	return got, m.editBindMounts(ctx, s, id, func(list []launch.Bind) ([]launch.Bind, error) {
		return withBind(list, bind, s.Home, got.Folder)
	})
}

// withBind is list with bind in it. asked is what a refusal calls the folder.
func withBind(list []launch.Bind, bind launch.Bind, home, asked string) ([]launch.Bind, error) {
	for _, o := range list { // the launcher leaves a nested one out
		if o.Path != bind.Path && (inFolder(o.Path, bind.Path) || inFolder(bind.Path, o.Path)) {
			return nil, &FolderError{Why: "nested", Folder: asked, What: HomeShort(home)(o.Path)}
		}
	}
	if i := slices.IndexFunc(list, func(b launch.Bind) bool { return b.Path == bind.Path }); i >= 0 {
		list[i] = bind
		return list, nil
	}
	if len(list) >= launch.MaxBinds {
		return nil, &FolderError{Why: "too_many", Folder: asked}
	}
	return append(list, bind), nil
}

// newBinds checks the folders that a new box is to have. A refusal names the
// folder as q does.
func newBinds(ctx context.Context, s Setup, q CreateRequest) (list []launch.Bind, err error) {
	for _, b := range q.BindMounts {
		got, err := q.Folders.CheckBind(ctx, s.BindRules(), b.Path)
		if refused := (*FolderError)(nil); errors.As(err, &refused) {
			refused.Folder, refused.From = b.Path, ""
		}
		if err != nil {
			return nil, err
		}
		// Given twice, the order would say which access it gets.
		if slices.ContainsFunc(list, func(o launch.Bind) bool { return o.Path == got.Path }) {
			return nil, &FolderError{Why: "twice", Folder: b.Path}
		}
		if list, err = withBind(list, launch.Bind{Path: got.Path, Write: b.Write, Keys: got.Keys}, s.Home, b.Path); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// RemoveBindMount takes path, in full or as the list shows it, off box id's
// list. One that isn't on it is done.
func (m *Manager) RemoveBindMount(ctx context.Context, s Setup, id, path string) error {
	return m.editBindMounts(ctx, s, id, func(list []launch.Bind) ([]launch.Bind, error) {
		short := HomeShort(s.Home)
		return slices.DeleteFunc(list, func(b launch.Bind) bool { return b.Path == path || short(b.Path) == path }), nil
	})
}

// editBindMounts changes box id's list in the box's turn, so that no start or
// deletion goes on meanwhile.
func (m *Manager) editBindMounts(ctx context.Context, s Setup, id string, edit func([]launch.Bind) ([]launch.Bind, error)) error {
	if !disposable.MatchString(id) || s.Unboxed || s.NoBoxes {
		return errStale
	}
	r, done, err := m.takeTurn(ctx, s, CreateRequest{}, id, nil, false)
	if err != nil {
		return err
	}
	defer done()
	b, err := r.load(ctx, id)
	if err != nil {
		return err
	}
	if b.Phase == "deleting" || b.Phase == "creating" {
		return errStale
	}
	list, err := launch.ReadBindMounts(b.ConfigHome, id)
	if err != nil {
		return err
	}
	if list, err = edit(list); err != nil {
		return err
	}
	if err := launch.WriteBindMounts(b.ConfigHome, id, list); err != nil {
		return err
	}
	m.changed(id, nil)
	return nil
}

// bindRows is b's list as the app shows it, with the home as ~. invocation is
// systemd's ID of the unit's run as the hub last saw it, or "" before it has
// asked: then the report there is, which each start replaces, is taken as this
// run's, as "unknown" would have the app ask for a restart.
func bindRows(b box, invocation string) []hub.BindMount {
	rows, short := bindStates(b, invocation), HomeShort(b.Home)
	for i := range rows {
		rows[i].Path, rows[i].At = short(rows[i].Path), bindDir+rows[i].Path
	}
	return rows
}

// bindStates is b's list with its paths in full. With the box running, the
// report of its start says what it has.
func bindStates(b box, invocation string) []hub.BindMount {
	rows := []hub.BindMount{}
	list, err := launch.ReadBindMounts(b.ConfigHome, b.ID)
	if err != nil {
		log.Printf("box %s: %v", b.ID, err)
		return rows
	}
	for _, m := range list {
		rows = append(rows, hub.BindMount{Path: m.Path, Write: m.Write, Keys: m.Keys})
	}
	if b.Phase != "running" {
		return rows
	}
	report, err := lastReport(b.RuntimeDir, b.ID, invocation)
	if err != nil {
		report = launch.BindReport{}
		log.Printf("box %s: what it has bind-mounted can't be read: %v", b.ID, err)
	}
	had := map[string]launch.BindMount{}
	for _, m := range report.Mounts {
		had[m.Path] = m
	}
	for i := range rows {
		row := &rows[i]
		got, started := had[row.Path]
		delete(had, row.Path)
		switch {
		case err != nil:
			row.State = "unknown"
		case report.Error != "": // the start couldn't read the list
			row.State, row.Why = "out", "failed"
		case !started || got.Write != row.Write:
			row.State = "next"
		case !got.Given:
			row.State, row.Why = "out", bindWhy(got.Why)
		}
	}
	for _, m := range report.Mounts {
		if _, gone := had[m.Path]; gone && m.Given {
			rows = append(rows, hub.BindMount{Path: m.Path, Write: m.Write, Keys: m.Keys, State: "removed"})
		}
	}
	return rows
}

// lastReport is runReport, or before the hub has asked for the run the report
// that is there.
func lastReport(runtime, id, invocation string) (launch.BindReport, error) {
	if invocation == "" {
		return launch.ReadBindReport(runtime, id)
	}
	return runReport(runtime, id, invocation)
}

var errNotBound = fmt.Errorf("%w: no bind mount holds it", ErrFolder)

// inBind refuses a folder under bindDir that isn't one of the bind mounts that
// the open box has now, or in one: also where a link in it leads out of them.
func (m *Manager) inBind(ctx context.Context, open *router, folder string) error {
	id := open.local.id
	report, err := lastReport(open.local.runtime, id, m.invocation(id))
	if err != nil {
		log.Printf("box %s: what it has bind-mounted can't be read: %v", id, err)
		return ErrFolder
	}
	has := func(folder string) bool {
		return slices.ContainsFunc(report.Mounts, func(b launch.BindMount) bool { return b.Given && inFolder(folder, bindDir+b.Path) })
	}
	if filepath.Clean(folder) != folder || !has(folder) {
		return errNotBound
	}
	real, err := open.look(ctx, folder)
	if err == nil && real != "" && !has(real) {
		return fmt.Errorf("%w: %s leads to %s", ErrFolder, folder, real)
	}
	return err
}

// lookIn prints where the folder $1 is once its links are followed, or why no
// agent can start in it.
const lookIn = `if ! [ -e "$1" ]; then echo missing; elif ! [ -d "$1" ]; then echo not_folder
elif cd "$1" 2>/dev/null; then pwd -P; else echo no_access; fi`

// look asks the open box for a folder's real path, as the box sees it. It is ""
// where the box doesn't say, and then the start shows whether the folder is there.
func (r *router) look(ctx context.Context, folder string) (real string, err error) {
	ctx, cancel := context.WithTimeout(ctx, folderTimeout)
	defer cancel()
	ctx, done, err := r.begin(ctx, true)
	if err != nil {
		return "", ErrNotOpen
	}
	defer done()
	cmd := client.Command{Args: []string{"/bin/sh", "-c", lookIn, "look", folder}, Env: []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}}
	out, err := r.client.Attach(ctx, cmd, nil, 2*unix.PathMax)
	said := strings.TrimSuffix(string(out), "\n")
	switch {
	case err == nil && filepath.IsAbs(said):
		return said, nil
	case err == nil && (said == "missing" || said == "not_folder" || said == "no_access"):
		return "", &FolderError{Why: said, Folder: homeShort(folder, r.home)}
	}
	log.Printf("box %s: whether it has a folder can't be told (%v): it said %.200q", r.local.id, err, said)
	return "", nil
}

var errOtherRun = errors.New("the report is of another start")

// runReport is the launcher's report of the unit's run invocation. A report
// that another run left says nothing of this one: an error.
func runReport(runtime, id, invocation string) (launch.BindReport, error) {
	r, err := launch.ReadBindReport(runtime, id)
	if err == nil && (r.Mounts != nil || r.Error != "") && r.Invocation != invocation {
		err = errOtherRun
	}
	if err != nil {
		return launch.BindReport{}, err
	}
	return r, nil
}

// invocation is systemd's ID of box id's unit run, as the hub last asked it.
func (m *Manager) invocation(id string) string {
	v, _ := m.invocations.Load(id)
	s, _ := v.(string)
	return s
}

// bindWhy is the app's word for why a start left a folder out.
func bindWhy(why string) string {
	switch why {
	case launch.FolderMissing, launch.FolderNotFolder:
		return "gone"
	case launch.FolderDenied:
		return "no_access"
	case launch.FolderLink, launch.FolderProtected:
		return why
	}
	return "failed"
}

// bindLine names box id's bind mounts to an agent that starts in it, which
// finds the rest out by itself. It is "" for a box without any.
func bindLine(runtime, id, invocation string) string {
	report, err := runReport(runtime, id, invocation)
	if err != nil {
		log.Printf("box %s: what it has bind-mounted can't be read: %v", id, err)
		return ""
	}
	var has, not []string
	for _, m := range report.Mounts {
		switch {
		case !m.Given:
			not = append(not, fmt.Sprintf("%s (%s)", m.Path, leftOut(m.Why)))
		case m.Write:
			has = append(has, bindDir+m.Path+" (read-write)")
		default:
			has = append(has, bindDir+m.Path+" (read-only)")
		}
	}
	var line string
	if len(has) > 0 {
		line = " Bind mounts of the user's folders: " + strings.Join(has, ", ") + "."
	}
	if len(not) > 0 {
		line += " Not mounted this time: " + strings.Join(not, ", ") + "."
	}
	return line
}

func leftOut(why string) string {
	switch bindWhy(why) {
	case "gone":
		return "it isn't there"
	case "link":
		return "a symbolic link is on the way"
	case "no_access":
		return "it can't be read"
	case "protected":
		return "it holds what no box may have"
	}
	return "it couldn't be mounted"
}

// bindsReach is reaches for what box id has bind-mounted: a path that the hub
// has come to protect since the box started, and that one of them holds or
// lies in. It compares names only, as a look at such a folder might hang.
func bindsReach(s Setup, id, invocation string) (reason string, err error) {
	report, err := runReport(s.RuntimeDir, id, invocation)
	if errors.Is(err, errOtherRun) {
		return "", nil // what the box has is unknown, and nothing is said of it
	} else if err != nil {
		return "check_failed", err
	}
	exempt := launch.BindExemptions(s.ConfigHome, s.DataHome)
	for _, p := range slices.Concat(s.Settings.Protect, []string{s.Settings.State}) {
		if slices.Contains(exempt, p) || inFolder(p, exempt[0]) {
			continue
		}
		for _, m := range report.Mounts {
			if m.Given && (inFolder(p, m.Path) || inFolder(m.Path, p)) {
				return "settings_changed", fmt.Errorf("the box's bind mount %s reaches %s", m.Path, p)
			}
		}
	}
	return "", nil
}
