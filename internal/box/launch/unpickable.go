package launch

import (
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"
)

// What a bind mount may not hold, for Unmountable.
const (
	HoldsNoclip = "noclip" // noclip's own files
	HoldsBox    = "box"    // a box's files
	HoldsSystem = "system" // the running programs of this computer
	HoldsKeys   = "keys"   // GnuPG's folder or the ssh-agent's socket
)

// Unmountable says which of the Holds keeps the folder at path, which has no
// links in it, from being bind-mounted into a box: it is, holds or lies in
// it, or has it mounted inside. It is "" for a folder a box may have. c needs
// Runtime, Data, Home, State, Protected and BindExempt, and keys are GnuPG's
// folder and the ssh-agent's socket. It asks the folder's filesystem, which may
// hang.
func Unmountable(c Config, keys []string, path string) (string, error) {
	table, err := mountTable()
	if err != nil {
		return "", err
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return "", err
	}
	defer unix.Close(fd)
	obj, err := (&setup{g: &guard{table: table}}).name(fd, path)
	if err != nil {
		return "", err
	}
	if pseudo(fd, path) != nil || interfaces("bind mount", obj.path) != nil {
		return HoldsSystem, nil
	}
	type held struct{ what, path string }
	all := []held{
		{HoldsBox, filepath.Join(c.Data, "boxes")},
		{HoldsBox, filepath.Join(c.State, "boxes")},
		{HoldsNoclip, c.State},
		{HoldsNoclip, filepath.Join(c.Home, ".local/bin/noclip")},
	}
	for _, p := range c.Protected {
		if !slices.Contains(c.BindExempt, p) && (len(c.BindExempt) == 0 || !within(p, c.BindExempt[0])) {
			all = append(all, held{HoldsNoclip, p})
		}
	}
	for _, p := range keys {
		all = append(all, held{HoldsKeys, p})
	}
	// The runtime folder last: a folder that holds it holds more of interest.
	for _, p := range append(all, held{HoldsSystem, c.Runtime}) {
		g := &guard{table: table}
		if _, err := g.add(p.path); err != nil {
			return "", err
		}
		if reaches(g, path, obj) != nil {
			return p.what, nil
		}
	}
	return "", nil
}
