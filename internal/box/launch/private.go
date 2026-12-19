package launch

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// unshare is util-linux's unshare(1).
const unshare = "/usr/bin/unshare"

// Private takes the namespace step: it re-executes the launcher's own
// program through unshare(1) with inner as its arguments, in a user and mount
// namespace of its own with every mount private, and returns only on
// failure. inner names the launcher's inner stage, which ends in Exec; Exec
// checks that the step took. Private runs before the launcher reads its
// settings or opens anything to mount, so mounts the host makes later never
// reach the box, and the topology the checks approve is the box's for life.
//
// Private takes the step every time it is called: nothing inherited, such
// as an environment variable, can skip it. unshare runs without --fork, so
// the launcher keeps its process: under the box's unit, the main process
// still ends as bubblewrap.
func Private(inner []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := slices.Concat(stage(), []string{exe}, inner)
	err = unix.Exec(args[0], args, os.Environ())
	return fmt.Errorf("the namespace step: %s: %w", args[0], err)
}

// stage is the namespace step's command, which ends where the launcher's own
// command follows: a new user namespace mapping the user to itself, and a new
// mount namespace with / made recursively private. A network namespace for
// the box joins here.
func stage() []string {
	return []string{unshare, "--user", "--map-current-user", "--mount", "--propagation", "private", "--"}
}

// privateMounts refuses a mount namespace where any mount still receives
// mounts from elsewhere: shared with a peer group, or a slave of one
// (mountinfo's optional fields, proc_pid_mountinfo(5)). It can't tell a
// namespace of the launcher's own from the host's when the host's mounts
// are private too: only Private makes that so.
func privateMounts() error {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		f := strings.Split(line, " ")
		sep := slices.Index(f, "-")
		if len(f) < 7 || sep < 6 {
			return fmt.Errorf("mountinfo line %q", line)
		}
		for _, tag := range f[6:sep] {
			if strings.HasPrefix(tag, "shared:") || strings.HasPrefix(tag, "master:") {
				return fmt.Errorf("mount %s receives mounts from the host (%s): the launcher must run in a private mount namespace", f[4], tag)
			}
		}
	}
	return nil
}
