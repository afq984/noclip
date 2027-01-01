package main

import (
	"cmp"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// maxBoxProgram bounds what the installer reads from a file that has the
// program's name.
const maxBoxProgram = 1 << 30

// afterCheck runs between finding no installed copy and publishing one, so a
// test can be the installer that wins the race.
var afterCheck = func() {}

// installBoxProgram publishes b, the box program, as
// dataHome/noclip/box-programs/noclip-box-<SHA-256 of b in hex> and returns
// that name. An installed copy that is complete is reused; any other file
// of that name is refused, never replaced. A new copy is written in the
// private folder noclip/box-staging, on the same filesystem, and renamed in
// when complete, so the programs folder, which the launcher mounts into every
// box, holds only finished programs. Older versions stay for the boxes that
// run them.
func installBoxProgram(dataHome string, b []byte) (string, error) {
	if len(b) == 0 {
		return "", errors.New("the box program is missing: build noclip with Bazel")
	}
	sum := sha256.Sum256(b)
	name := "noclip-box-" + hex.EncodeToString(sum[:])
	dir, err := openPrivate(dataHome, "noclip", "box-programs")
	if err != nil {
		return "", err
	}
	defer unix.Close(dir)
	stage, err := openPrivate(dataHome, "noclip", "box-staging")
	if err != nil {
		return "", err
	}
	defer unix.Close(stage)
	err = checkBoxProgram(dir, name, sum)
	if errors.Is(err, fs.ErrNotExist) {
		afterCheck()
		err = publish(stage, dir, name, b, 0700, unix.RENAME_NOREPLACE)
		if errors.Is(err, fs.ErrExist) { // another install won
			err = checkBoxProgram(dir, name, sum)
		}
	}
	if err != nil {
		return "", fmt.Errorf("install box program: %w", err)
	}
	return name, syncDir(dir)
}

// installHubPrograms publishes the programs that speak to the serving hub:
// noclip-api, which agents run, and noclip-ops, which the hub runs in boxes.
// noclip-msg is noclip-api under its earlier name, for the agents that were told
// of that one: those running over an update, and those whose harness keeps the
// words a session started with. One that fails doesn't keep the others away.
func installHubPrograms(dataHome string) error {
	return cmp.Or(installHubProgram(dataHome, "noclip-api", embeddedMsg), installHubProgram(dataHome, "noclip-msg", embeddedMsg),
		installHubProgram(dataHome, "noclip-ops", embeddedOps))
}

// hubPrograms returns installHubPrograms for a serving hub, which does no more once it has worked:
// no other hub writes there meanwhile.
func hubPrograms(dataHome string) func() error {
	var one sync.Mutex
	there := false
	return func() error {
		one.Lock()
		defer one.Unlock()
		if there {
			return nil
		}
		err := installHubPrograms(dataHome)
		there = err == nil
		return err
	}
}

// installHubProgram publishes b as name in the programs folder. Unlike a box
// program, a different one replaces it, running boxes' too: it keeps no state,
// and it is the serving hub's.
func installHubProgram(dataHome, name string, b []byte) error {
	if len(b) == 0 {
		return errors.New(name + " is missing: build noclip with Bazel")
	}
	dir, err := openPrivate(dataHome, "noclip", "box-programs")
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	stage, err := openPrivate(dataHome, "noclip", "box-staging")
	if err != nil {
		return err
	}
	defer unix.Close(stage)
	if checkBoxProgram(dir, name, sha256.Sum256(b)) == nil {
		return syncDir(dir)
	}
	if err := publish(stage, dir, name, b, 0700, 0); err != nil {
		return fmt.Errorf("install %s: %w", name, err)
	}
	return nil
}

// checkBoxProgram opens dir/name without following a link and accepts it only
// if it is a regular file, the user's, on the folder's own mount (no other
// mount covers it), with one name, mode 0700 and the digest want. A missing
// file gives fs.ErrNotExist.
func checkBoxProgram(dir int, name string, want [32]byte) error {
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		return fs.ErrNotExist
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	conflict := fmt.Errorf("%s exists and is not the embedded box program", name)
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Getuid()) || st.Nlink != 1 || st.Mode&07777 != 0700 {
		return conflict
	}
	fileMount, err := mountOf(fd)
	if err != nil {
		return err
	}
	if dirMount, err := mountOf(dir); err != nil || dirMount != fileMount {
		return conflict
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, maxBoxProgram)); err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(h.Sum(nil), want[:]) != 1 {
		return conflict
	}
	return nil
}
