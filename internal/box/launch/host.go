package launch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// HostSettings are the host box's settings. The hub writes them, atomically, to
// $XDG_CONFIG_HOME/noclip/host/settings.json (folder 0700, file 0600). Every
// field is required.
type HostSettings struct {
	// Program is the versioned file name of the box process in the
	// box-programs folder.
	Program string `json:"program"`
	// State is the hub's effective state folder; the host's journals are in
	// State/boxes/host.
	State string `json:"state"`
}

// ReadHostSettings reads the host box's settings from configHome, as strictly
// as ReadSettings reads a box's.
func ReadHostSettings(configHome string) (HostSettings, error) {
	var s HostSettings
	_, err := readPrivate(configHome, &s, "host settings", "noclip", "host", "settings.json")
	return s, err
}

// HostConfig describes the host box. It has no mounts, so there is nothing to
// choose but where things are.
type HostConfig struct {
	// Home, Runtime, Data and State are as in Config.
	Home, Runtime, Data, State string
	// Program is the file in Data/box-programs that runs as the box process.
	Program string
}

// HostReexec replaces the process with `inner` of the same program, the stage
// that runs Host, with descriptor 3 taken. Host puts the listener there, and a
// Go runtime may already hold 3 for its poller: in the new image, whatever is
// on 3 is not the runtime's, as in Private. It returns only on failure.
func HostReexec(inner string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := reserve(); err != nil {
		return err
	}
	if _, err := unix.FcntlInt(3, unix.F_SETFD, 0); err != nil {
		return err
	}
	return unix.Exec(exe, []string{exe, inner}, os.Environ())
}

// Host starts the host box: it makes the box's journal folder, runtime folder
// and listening socket, as for a box, and replaces the process with the box
// program, in the user's home, with no namespace and no mount of its own. It
// creates nothing outside those two folders. The box process and what it starts
// get the user's umask and a box's environment, only HOME and PATH; the hub
// gives each command its own. It returns only on failure. The caller is the
// stage HostReexec starts.
func Host(c HostConfig) error {
	for what, p := range map[string]string{"home": c.Home, "runtime folder": c.Runtime,
		"data folder": c.Data, "state folder": c.State} {
		if err := cleanAbs(what, p); err != nil {
			return err
		}
	}
	if err := programName(c.Program); err != nil {
		return err
	}
	program := filepath.Join(c.Data, "box-programs", c.Program)
	var st unix.Stat_t
	if err := unix.Lstat(program, &st); err != nil {
		return fmt.Errorf("box program %s: %w", program, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0111 == 0 {
		return fmt.Errorf("box program %s must be an executable file", program)
	}
	if err := os.Chdir(c.Home); err != nil {
		return err
	}
	// What HostReexec left on 3 has no close-on-exec flag. The Go runtime's own
	// descriptors have one.
	if flags, err := unix.FcntlInt(3, unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC != 0 {
		return errors.New("descriptor 3 isn't kept for the socket: use noclip host start")
	}
	table, err := mountTable()
	if err != nil {
		return err
	}
	s := &setup{g: &guard{table: table}}
	defer func() {
		for _, fd := range s.opened {
			unix.Close(fd)
		}
	}()
	journals, err := s.boxDir(ownFolder{root: c.State, parts: []string{"boxes", HostID}}, true)
	if err != nil {
		return err
	}
	listener, err := Listen(c.Runtime, HostID)
	if err != nil {
		return err
	}
	// A failed launch stops listening, so a retry can start the box.
	defer unix.Close(listener)
	if err := place(listener, 3); err != nil {
		return err
	}
	err = unix.Exec(program, []string{program, "--state", journals.path},
		[]string{"HOME=" + c.Home, "PATH=" + systemPath})
	return errors.Join(fmt.Errorf("start %s: %w", program, err), unix.Close(3))
}
