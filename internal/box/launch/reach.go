package launch

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/afq984/noclip/internal/box/harness"
	"golang.org/x/sys/unix"
)

// Reached returns those of paths, and of c.State, that a box's mounts reach, by
// the launcher's test. Every box mounts the same places beside its bind mounts,
// so this covers every box ID and harness; it doesn't look at bind mounts. c
// needs Home, Data, Programs and State. c.State holds the boxes' journals, so
// those may sit in it.
func Reached(c Config, paths []string) (reached []string, err error) {
	table, err := mountTable()
	if err != nil {
		return nil, err
	}
	g := &guard{table: table}
	for _, path := range append(slices.Clone(paths), c.State) {
		// A path that can't be followed, such as one in a folder the user
		// can't read, is compared as written.
		g.add(path)
	}
	journals := filepath.Join(c.State, "boxes")
	mounts := []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/etc", c.Programs, filepath.Join(c.Data, "boxes"), journals}
	for _, in := range harness.Table {
		command := filepath.Join(c.Home, in.Command)
		if in.Releases != "" {
			// Only the folder is mounted, and only if the launcher takes the command.
			home, homeErr := resolve(c.Home)
			target, err := resolve(command)
			if homeErr == nil && err == nil && released(in, home, target) {
				mounts = append(mounts, filepath.Dir(target))
			}
			continue
		}
		mounts = append(mounts, command)
		if in.Versions != "" {
			mounts = append(mounts, filepath.Join(c.Home, in.Versions))
		}
	}
	for _, mount := range mounts {
		fd, err := unix.Open(mount, unix.O_PATH|unix.O_CLOEXEC, 0)
		if err != nil {
			continue // the launcher couldn't mount it either
		}
		real, linkErr := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
		name, idErr := identify(table, fd, real)
		info, statErr := os.Stat(real)
		unix.Close(fd)
		if err := errors.Join(linkErr, idErr, statErr); err != nil {
			return reached, err // what was found still counts
		}
		for _, p := range g.paths {
			own := mount == journals && p.names[0] == c.State
			one := &guard{paths: []*protected{p}}
			if !own && !slices.Contains(reached, p.names[0]) && one.check([]string{mount, real}, name, info, nil) != nil {
				reached = append(reached, p.names[0])
			}
		}
	}
	return reached, nil
}
