package boxes

// Choosing a bind mount: the folder picker's worker looks at the folder, so
// that the same limits and the same words apply.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/afq984/noclip/internal/box/harness"
	"github.com/afq984/noclip/internal/box/launch"
	"golang.org/x/sys/unix"
)

// MaxBindPath is the longest folder a box can be given, as a start takes.
const MaxBindPath = 256

// BindRules are what a bind mount may not hold: the launcher's own rules.
type BindRules struct {
	Config launch.Config // Runtime, Data, Home, State, Protected and BindExempt
	Keys   []string      // GnuPG's folder and the ssh-agent's socket
}

// BindFolder is a folder that a box may have bind-mounted.
type BindFolder struct {
	Path   string   // the real one, in full
	Folder string   // as the app shows it
	Keys   []string // known places of login keys that it is, holds or lies in
}

// baseLoginPlaces are general non-harness folders known to hold logins.
var baseLoginPlaces = []string{".ssh", ".aws", ".config/gh"}

// loginPlaces returns baseLoginPlaces followed by each harness's login folder
// derived from harness.Table in table order.
func loginPlaces() []string {
	places := slices.Clone(baseLoginPlaces)
	for _, h := range harness.Table {
		if len(h.LoginFiles) == 0 {
			continue
		}
		if dir := loginRoot(h.LoginFiles[0]); dir != "" && !slices.Contains(places, dir) {
			places = append(places, dir)
		}
	}
	return places
}

// loginRoot maps a home-relative login file path to the folder warned about:
// its top-level folder, or the full parent under shared XDG roots (.config, .local).
func loginRoot(p string) string {
	dir := filepath.Dir(p)
	if dir == "." || dir == "" {
		return ""
	}
	first, _, ok := strings.Cut(dir, "/")
	if !ok || first == ".config" || first == ".local" {
		return dir
	}
	return first
}

// CheckBind checks that a box could have folder bind-mounted, with its links
// followed. It refuses with a *FolderError, as a list does.
func (b *FolderBrowser) CheckBind(ctx context.Context, rules BindRules, folder string) (BindFolder, error) {
	page, err := b.Do(ctx, FolderRequest{Folder: folder, Bind: &rules})
	if err == nil && page.Bind == nil {
		err = errors.New("the folder wasn't checked")
	}
	if err != nil {
		return BindFolder{}, err
	}
	return *page.Bind, nil
}

// bindable is the worker's look at a folder that the picker would list: fd is
// the folder and real its path.
func bindable(rules BindRules, fd int, real string, refusal *FolderError, short func(string) string) (*BindFolder, error) {
	refuse := func(why string) (*BindFolder, error) {
		refusal.Why = why
		return nil, refusal
	}
	if len(real) > MaxBindPath {
		return refuse("too_long")
	}
	read, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return refuse("no_access")
	}
	unix.Close(read)
	what, err := launch.Unmountable(rules.Config, rules.Keys, real)
	if err != nil {
		return nil, err
	}
	if what != "" {
		refusal.What = what
		return refuse("holds")
	}
	p := &BindFolder{Path: real, Folder: short(real)}
	for _, place := range loginPlaces() {
		path := filepath.Join(rules.Config.Home, place)
		if to, err := filepath.EvalSymlinks(path); err == nil {
			path = to
		}
		switch {
		case inFolder(real, path):
			p.Keys = append(p.Keys, "~/"+place)
		case inFolder(path, real):
			if _, err := os.Lstat(path); err == nil {
				p.Keys = append(p.Keys, short(path))
			}
		}
	}
	return p, nil
}

// inFolder reports whether path is dir or in it.
func inFolder(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}
