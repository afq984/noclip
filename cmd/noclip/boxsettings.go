package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/box/creds"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/herdrsock"
	"github.com/afq984/noclip/internal/hub/api"
	"github.com/afq984/noclip/internal/hub/boxes"
)

// hubServing is what the hub serves with once its defaults, settings file and
// flags are applied. The hub serves with these values and protects them, so a
// path it uses cannot be left out of a box's settings.
type hubServing struct {
	State, Admin, Config string // --state, --admin and --config
	Exe, Cwd             string // the running hub's executable and working folder
	Headless             bool
	Cfg                  settings // with --assets and --coord applied
}

// boxPaths returns the folder holding the boxes' journals and the paths no
// box's mount may reach, for launch.Settings. The paths come from the hub's
// values and its environment, whether or not they exist yet, absolute, in
// the spelling given: a relative path is anchored at the working folder, and a
// path with a .. part (which could follow a link), one that isn't text, and a
// socket in the abstract namespace (a leading @) are refused. The list is sorted and holds each path once. It leaves out the
// state folder, which the launcher protects itself and exempts for the box's
// own journals, and refuses a path that holds the state folder.
func (h hubServing) boxPaths() (state string, protect []string, err error) {
	var bad error
	// anchor checks the whole path the hub will open, the working folder
	// included, before cleaning it: a .. after a link, in either, would name
	// another folder once cleaned.
	anchor := func(what, p string) string {
		if p != "" && !filepath.IsAbs(p) {
			p = h.Cwd + "/" + p
		}
		switch {
		case p == "" || !utf8.ValidString(p) || strings.ContainsRune(p, 0):
			bad = cmp.Or(bad, fmt.Errorf("%s %q is not a usable path", what, p))
		case slices.Contains(strings.Split(p, "/"), ".."):
			bad = cmp.Or(bad, fmt.Errorf("%s %q has a .. part, which can follow a link", what, p))
		}
		return filepath.Clean(p)
	}
	need := func(what, p string) { protect = append(protect, anchor(what, p)) }
	add := func(what, p string) {
		if p != "" {
			need(what, p)
		}
	}
	// A socket named with a leading @ is an abstract address on Linux, which
	// no file mount can protect, so it is refused rather than anchored.
	socket := func(what, p string) {
		if strings.HasPrefix(p, "@") {
			bad = cmp.Or(bad, fmt.Errorf("%s %q is an abstract socket address, which a box could reach", what, p))
		}
		need(what, p)
	}
	if !filepath.IsAbs(h.Cwd) {
		return "", nil, errors.New("the hub's working folder is unknown")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", nil, err
	}
	configHome, dataHome := xdg("XDG_CONFIG_HOME", ".config"), xdg("XDG_DATA_HOME", ".local/share")
	state = anchor("state folder", h.State)
	need("configuration folder", configHome+"/noclip")
	need("user manager configuration", configHome+"/systemd")
	need("user units", dataHome+"/systemd")
	need("user manager environment", configHome+"/environment.d")
	need("configuration file", h.Config)
	socket("admin socket", h.Admin)
	if !h.Headless {
		if !strings.HasPrefix(h.Cfg.Listen, "unix:") {
			return "", nil, fmt.Errorf("boxes need the hub to listen on a unix: socket, not %q", h.Cfg.Listen)
		}
		path, err := unixListenPath(h.Cfg.Listen)
		if err != nil {
			return "", nil, err
		}
		need("listen socket", path)
		add("assets folder", h.Cfg.Assets)
	}
	need("hub executable", h.Exe)
	need("installed hub", home+"/.local/bin/noclip")
	// The local coordinator is run from this cache, whatever its source.
	need("coordinator cache", home+"/.cache/noclip")
	need("program staging folder", dataHome+"/noclip/box-staging")
	add("coordinator", h.Cfg.Coordinator)
	need("herdr folder", configHome+"/herdr")
	if p := os.Getenv("HERDR_SOCKET_PATH"); p != "" {
		socket("HERDR_SOCKET_PATH", p)
	}
	herdr, err := herdrSocket(h.Cfg.CoordinatorArgs)
	if err != nil {
		return "", nil, err
	}
	socket("herdr socket", herdr)
	for _, p := range agentwire.SocketCandidates() {
		socket("agent socket", p)
	}
	if p := os.Getenv("SSH_AUTH_SOCK"); p != "" {
		socket("SSH_AUTH_SOCK", p)
	}
	if p := os.Getenv("GNUPGHOME"); p != "" {
		need("GNUPGHOME", p)
	} else {
		need("GnuPG folder", home+"/.gnupg")
	}
	if bad != nil {
		return "", nil, bad
	}
	slices.Sort(protect)
	protect = slices.DeleteFunc(slices.Compact(protect), func(p string) bool { return p == state })
	for _, p := range protect {
		if strings.HasPrefix(state, p+"/") {
			return "", nil, fmt.Errorf("the state folder %s is inside protected %s, so no box could keep its journals", state, p)
		}
	}
	return state, protect, nil
}

// herdrSocket is the socket the local coordinator will use, which it chooses
// from its own flags as cmd/coord does: --herdr-socket, else the named
// --herdr-session, else the unnamed default.
func herdrSocket(args []string) (string, error) {
	fs := flag.NewFlagSet("coordinator", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Bool("debug", false, "")
	fs.Bool("stdio", false, "")
	session, socket := fs.String("herdr-session", "", ""), fs.String("herdr-socket", "", "")
	if err := fs.Parse(append([]string{"--stdio"}, args...)); err != nil {
		return "", fmt.Errorf("coordinator_args: %w", err)
	}
	if strings.ContainsAny(*session, "/\\") || *session == "." || *session == ".." {
		return "", errors.New("coordinator_args: invalid herdr session name")
	}
	return cmp.Or(*socket, herdrsock.SocketPath(*session)), nil
}

// maxBoxSettings is the most the launcher reads of a settings file.
const maxBoxSettings = 1 << 20

// publishBoxSettings writes s as box id's settings,
// configHome/noclip/boxes/<id>.json, atomically: a reader sees the old file
// or the new one. The folder must be private and the user's, below configHome
// without a link; the file is 0600, written and synced beside its name and
// renamed over it. It then reads the file back with launch.ReadSettings and
// refuses to succeed unless it holds s.
func publishBoxSettings(configHome, id string, s launch.Settings) error {
	return publishBoxSettingsAt(configHome, id, s, 0, false)
}

func publishBoxSettingsAt(configHome, id string, s launch.Settings, flags uint, verifyOnly bool) error {
	if !launch.ValidID(id) {
		return fmt.Errorf("invalid box ID %q", id)
	}
	for _, list := range []*[]string{&s.Harnesses, &s.Picks, &s.Protect} {
		if *list == nil {
			*list = []string{}
		}
	}
	if len(s.Picks) > 0 {
		return errors.New("picked folders are not yet implemented")
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(b) > maxBoxSettings {
		return fmt.Errorf("box %s settings are larger than %d bytes", id, maxBoxSettings)
	}
	dir, err := openPrivate(configHome, "noclip", "boxes")
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	file := id + ".json"
	var st unix.Statx_t
	switch err := unix.Statx(dir, file, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS|unix.STATX_MNT_ID, &st); {
	case err == unix.ENOENT && !verifyOnly:
	case err != nil:
		return err
	case st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Getuid()) || st.Mode&0777 != 0600:
		return fmt.Errorf("%s/noclip/boxes/%s must be a regular file, the user's, mode 0600", configHome, file)
	}
	if verifyOnly {
		// A crash can leave the rename visible before the directory sync.
		m, err := mountOf(dir)
		if err != nil || st.Mask&unix.STATX_MNT_ID == 0 || st.Mnt_id != m || st.Nlink != 1 {
			return errors.New("mounted or linked box settings")
		}
		if err := syncDir(dir); err != nil {
			return err
		}
	} else if err := publish(dir, dir, file, b, 0600, flags); err != nil {
		return err
	}
	got, err := launch.ReadSettings(configHome, id)
	if err == nil && !reflect.DeepEqual(got, s) {
		err = errors.New("they differ from what was written")
	}
	if err != nil {
		return fmt.Errorf("box %s settings as published: %w", id, err)
	}
	return nil
}

var folderStatx = unix.Statx

func emptyBoxFolder(fd int) error {
	var buf [4096]byte
	for {
		n, err := unix.ReadDirent(fd, buf[:])
		if err != nil || n == 0 {
			return err
		}
		if _, entries, _ := unix.ParseDirent(buf[:n], 1, nil); entries != 0 {
			return errors.New("new folder is not empty")
		}
	}
}

// Take ownership of dir. Only an exclusive mkdir can issue a proof.
// openOwned checks the opened directory and syncs its parent before returning.
func boxFolder(dir int, base, name, role string, save boxes.SaveFolder) (int, error) {
	if role == "journal" || role == "runtime" {
		var st unix.Stat_t
		if unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW) != unix.ENOENT {
			return openOwned(dir, base, true, 0, name)
		}
	}
	// Linux can stamp a new inode with the coarse wall clock. Reject
	// older or occupied replacements between mkdir and open.
	var before unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_REALTIME_COARSE, &before); err != nil {
		unix.Close(dir)
		return -1, err
	}
	fd, err := openOwned(dir, base, true, unix.O_CREAT|unix.O_EXCL, name)
	if err != nil {
		return -1, err
	}
	var st unix.Statx_t
	const mask = unix.STATX_INO | unix.STATX_BTIME
	if err = emptyBoxFolder(fd); err == nil {
		err = folderStatx(fd, "", unix.AT_EMPTY_PATH, mask, &st)
	}
	if err == nil {
		switch {
		case st.Mask&unix.STATX_BTIME != 0 && (st.Btime.Sec < before.Sec ||
			st.Btime.Sec == before.Sec && int64(st.Btime.Nsec) < before.Nsec):
			err = errors.New("folder predates creation")
		case st.Mask&mask != mask:
			fmt.Fprintf(os.Stderr, "%s/%s: no folder proof (inode or birth time unavailable)\n", base, name)
			return fd, nil
		default:
			err = save(role, st.Ino, st.Btime)
		}
	}
	if err != nil {
		unix.Close(fd)
		return -1, fmt.Errorf("%s/%s: record folder proof: %w", base, name, err)
	}
	return fd, nil
}

var firstLogins = creds.First

// hostUnit runs and asks about a unit of the user manager's.
func hostUnit(ctx context.Context, id, op string) (string, error) {
	return boxUnit(ctx, id, op, "/sys/fs/cgroup")
}

// hostEnvironment names all that a host agent gets of the hub's environment
// beside a box's. Nothing else passes, so no HERDR_ variable can: hooks would
// report a host agent as the agent of that pane.
var hostEnvironment = []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "SSH_AUTH_SOCK", "USER", "SHELL"}

// hostSetup is the host's: its own program and settings file, and none of the
// boxes' checks, as nothing is mounted.
func (h hubServing) hostSetup() (boxes.Setup, error) {
	if len(embeddedBox) == 0 {
		return boxes.Setup{}, errors.New("the box program is missing: build noclip with Bazel")
	}
	state := h.State
	if !filepath.IsAbs(state) {
		state = filepath.Join(h.Cwd, state)
	}
	s := boxes.Setup{Unboxed: true, Home: os.Getenv("HOME"), RuntimeDir: os.Getenv("XDG_RUNTIME_DIR"),
		DataHome: xdg("XDG_DATA_HOME", ".local/share"), ConfigHome: xdg("XDG_CONFIG_HOME", ".config"),
		Settings: launch.Settings{State: filepath.Clean(state), Protect: []string{}, Picks: []string{},
			Program: fmt.Sprintf("noclip-box-%x", sha256.Sum256(embeddedBox))},
		Unit: hostUnit}
	for _, name := range hostEnvironment {
		if v, ok := os.LookupEnv(name); ok {
			s.Env = append(s.Env, name+"="+v)
		}
	}
	// The launcher makes its own folders: only the program and the settings
	// are the hub's to put there.
	s.Republish = func(_ string, want launch.Settings, _ boxes.SaveFolder) error {
		// The app may show this beside an agent's folder: what failed is said, and where.
		failed := func(what, dir string, err error) error {
			return unready(fmt.Errorf("the host's %s in %s: %w", what, boxes.HomeShort(s.Home)(dir), err))
		}
		programs, settings := filepath.Join(s.DataHome, "noclip"), filepath.Join(s.ConfigHome, "noclip/host")
		if err := installMsgProgram(s.DataHome, embeddedMsg); err != nil {
			return failed("program can't be installed", programs, err)
		}
		installed, err := installBoxProgram(s.DataHome, embeddedBox)
		if err != nil {
			return failed("program can't be installed", programs, err)
		}
		if installed != want.Program {
			return errors.New("box program changed")
		}
		data, err := json.Marshal(launch.HostSettings{Program: want.Program, State: want.State})
		if err != nil {
			return err
		}
		dir, err := openPrivate(s.ConfigHome, "noclip", "host")
		if err != nil {
			return failed("settings can't be written", settings, err)
		}
		defer unix.Close(dir)
		if err := publish(dir, dir, "settings.json", data, 0600, 0); err != nil {
			return failed("settings can't be written", settings, err)
		}
		return nil
	}
	return s, nil
}

// unready has the app told what the host refused.
func unready(err error) error { return fmt.Errorf("%w: %w", api.NotSetUp(err.Error()), err) }

// boxSetup uses the serving hub's effective paths and native program.
func (h hubServing) boxSetup() (boxes.Setup, error) {
	if len(embeddedBox) == 0 {
		return boxes.Setup{}, errors.New("the box program is missing: build noclip with Bazel")
	}
	state, protect, err := h.boxPaths()
	if err != nil {
		return boxes.Setup{}, err
	}
	s := boxes.Setup{Home: os.Getenv("HOME"), RuntimeDir: os.Getenv("XDG_RUNTIME_DIR"),
		DataHome: xdg("XDG_DATA_HOME", ".local/share"), ConfigHome: xdg("XDG_CONFIG_HOME", ".config"),
		Settings: launch.Settings{State: state, Protect: protect, Picks: []string{}, Program: fmt.Sprintf("noclip-box-%x", sha256.Sum256(embeddedBox))}}
	s.Unit = hostUnit
	openHome := func(id string, save boxes.SaveFolder) (int, error) {
		dir, err := openPrivate(s.DataHome, "noclip", "boxes")
		if err != nil {
			return -1, err
		}
		base := s.DataHome + "/noclip/boxes"
		if save == nil {
			return openOwned(dir, base, true, 0, id, "home")
		}
		box, err := boxFolder(dir, base, id, "data", save)
		if err != nil {
			return -1, err
		}
		return boxFolder(box, base+"/"+id, "home", "home", save)
	}
	home := func(id string, save boxes.SaveFolder) (int, error) {
		for _, p := range []struct{ root, dir, entry string }{
			{state, "boxes", id}, {s.RuntimeDir, "noclip/boxes", id}, {s.ConfigHome, "noclip/boxes", id + ".json"},
		} {
			dir, err := openPrivate(p.root, strings.Split(p.dir, "/")...)
			if err != nil {
				return -1, err
			}
			defer unix.Close(dir)
			var st unix.Stat_t
			if (save != nil || p.entry == id) && unix.Fstatat(dir, p.entry, &st, unix.AT_SYMLINK_NOFOLLOW) != unix.ENOENT {
				return -1, errors.New("box path unavailable")
			}
		}
		return openHome(id, save)
	}
	// Check a new box before saving it or reading any login file.
	s.Ready = func(names []string) error {
		if err := api.CheckNewBoxHarnesses(names); err != nil {
			return err
		}
		for _, p := range [][2]string{{state, "boxes"}, {s.RuntimeDir, "noclip/boxes"}, {s.ConfigHome, "noclip/boxes"}, {s.DataHome, "noclip/boxes"}} {
			dir, err := openPrivate(p[0], strings.Split(p[1], "/")...)
			if err != nil {
				return unready(err)
			}
			unix.Close(dir)
		}
		var enabled []creds.Harness
		for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
			enabled = append(enabled, creds.Harness(name))
		}
		if err := creds.Check(s.Home, enabled); err != nil {
			return unready(err)
		}
		return nil
	}
	s.Prepare = func(ctx context.Context, id string, names []string, save boxes.SaveFolder) ([]string, error) {
		if save == nil {
			return nil, errors.New("missing box folder recorder")
		}
		fd, err := home(id, save)
		if err != nil {
			return nil, err
		}
		defer unix.Close(fd)
		var enabled []creds.Harness
		for _, name := range names {
			enabled = append(enabled, creds.Harness(name))
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		missing, err := firstLogins(s.Home, fmt.Sprintf("/proc/self/fd/%d", fd), enabled)
		if err != nil {
			return missing, err
		}
		again, err := home(id, nil)
		if err != nil {
			return missing, err
		}
		defer unix.Close(again)
		var a, b unix.Stat_t
		if unix.Fstat(fd, &a) != nil || unix.Fstat(again, &b) != nil || a.Dev != b.Dev || a.Ino != b.Ino {
			return missing, errors.New("box home changed")
		}
		return missing, syncDir(fd)
	}
	// The box may have put anything at the name, a link out of it included, so
	// nothing is opened or followed there: mkdirat makes a folder in the home,
	// or finds the name taken.
	s.MakeWork = func(id string) error {
		fd, err := openHome(id, nil)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		if err := makeDir(fd, "work", 0755); err != nil && err != unix.EEXIST {
			return err
		}
		return nil
	}
	publish := func(id string, want launch.Settings, first, replace bool) error {
		if !first && !replace {
			// Check the saved revision before considering today's installation.
			if err := publishBoxSettingsAt(s.ConfigHome, id, want, 0, true); !errors.Is(err, unix.ENOENT) {
				return err
			}
			current := s.Settings
			current.Harnesses = want.Harnesses
			if !reflect.DeepEqual(current, want) {
				return errors.New("box installation settings changed")
			}
		}
		open := home
		if replace {
			open = openHome
		}
		fd, err := open(id, nil)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		if err := installMsgProgram(s.DataHome, embeddedMsg); err != nil {
			return err
		}
		installed, err := installBoxProgram(s.DataHome, embeddedBox)
		if err != nil {
			return err
		}
		if installed != want.Program {
			return errors.New("box program changed")
		}
		if replace {
			return publishBoxSettings(s.ConfigHome, id, want)
		}
		return publishBoxSettingsAt(s.ConfigHome, id, want, unix.RENAME_NOREPLACE, false)
	}
	s.Publish = func(id string, want launch.Settings, first bool) error { return publish(id, want, first, false) }
	s.Republish = func(id string, want launch.Settings, save boxes.SaveFolder) error {
		if save == nil {
			return errors.New("missing box folder recorder")
		}
		// A failed save has database text, which stays in the log.
		var unsaved error
		record := func(role string, inode uint64, birth unix.StatxTimestamp) error {
			unsaved = save(role, inode, birth)
			return unsaved
		}
		if err := publish(id, want, false, true); err != nil {
			return unready(err)
		}
		for _, p := range []struct{ role, root, dir string }{
			{"journal", state, "boxes"}, {"runtime", s.RuntimeDir, "noclip/boxes"},
		} {
			dir, err := openPrivate(p.root, strings.Split(p.dir, "/")...)
			if err != nil {
				return unready(err)
			}
			fd, err := boxFolder(dir, p.root+"/"+p.dir, id, p.role, record)
			if unsaved != nil {
				return err
			} else if err != nil {
				return unready(err)
			}
			unix.Close(fd)
		}
		return nil
	}
	return s, nil
}
