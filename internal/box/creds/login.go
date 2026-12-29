package creds

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/box/wire"
)

// maxLogin leaves room for the JSON envelope around one base64 input.
const maxLogin = (wire.MaxRequest - 128) / 4 * 3

// Login is a harness's login file as it is on the host, to be copied into a
// box again. Data is a secret: it goes to the box and nowhere else.
type Login struct {
	Path string // relative to the home, from the harness table
	Data []byte
}

// Logins reads the login files of the harness that are there on the host. It
// follows no link, and takes only a regular file with one link. A file that is
// empty, changes while it is read, or is a .json file that isn't whole JSON is
// an error: its copy would replace a login that may work.
func Logins(hostHome string, h Harness) ([]Login, error) {
	selected, err := selectLogins([]Harness{h})
	if err != nil {
		return nil, err
	}
	var found []Login
	_, err = copyLogins(hostHome, selected, func(path string, src *os.File) error {
		if src == nil {
			return nil
		}
		data, err := readWhole(path, src)
		found = append(found, Login{path, data})
		return err
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

func readWhole(path string, src *os.File) ([]byte, error) {
	before, err := src.Stat()
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(src, maxLogin+1))
	if err != nil {
		return nil, err
	}
	after, err := src.Stat()
	switch {
	case err != nil:
		return nil, err
	case len(data) > maxLogin:
		return nil, wire.ErrSize
	case len(data) == 0:
		return nil, errors.New("the login file is empty")
	case after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) || int64(len(data)) != after.Size():
		return nil, errors.New("the login file changed while it was read")
	case strings.HasSuffix(path, ".json") && !json.Valid(data):
		return nil, errors.New("the login file isn't whole JSON")
	}
	return data, nil
}

// Command is run in the box, attached, with the login as its input, to replace
// the box's login file. It writes a temporary file and renames it onto the
// target only if all of the input came. The last it writes says what came of
// it: Copied, or "failed", which leaves the old login as it was. No word means
// that nothing is known. Nothing else is written, so nothing of the login is.
func (l Login) Command() []string {
	// Only fixed relative paths from the harness table appear in the command.
	// The expected byte count is passed as $1.
	path, dir := l.Path, filepath.Dir(l.Path)
	script := "exec 2>/dev/null; umask 077; " +
		"fail() { echo failed; exit 1; }; " +
		// Some shells run an EXIT trap on a signal only by way of this.
		"trap 'exit 1' TERM HUP; " +
		"cd \"${HOME:?}\" || fail; " +
		"mkdir -p " + dir + " || fail; " +
		// A box killed during a copy leaves its file, with as much of a login
		// as had come. The hub runs one copy at a time, so none is in use.
		"rm -f -- " + dir + "/.noclip." + strings.Repeat("[A-Za-z0-9]", 6) + "; " +
		"tmp=$(mktemp " + dir + "/.noclip.XXXXXX) || fail; " +
		"trap 'rm -f \"$tmp\"' EXIT; " +
		// head ends at the count, without the end of input.
		"head -c \"$1\" > \"$tmp\" || fail; " +
		"size=$(wc -c < \"$tmp\" | tr -d '[:space:]') || fail; " +
		"[ \"$size\" = \"$1\" ] || fail; " +
		// A FIFO or other non-regular destination must not be replaced
		// by a rename either. A link, broken or not, is replaced itself:
		// mv -fT treats the destination as a file, so a link to a
		// directory is replaced rather than moved into.
		"if [ -e " + path + " ] && [ ! -f " + path + " ] && [ ! -L " + path + " ]; then fail; fi; " +
		"chmod 0600 \"$tmp\" || fail; " +
		"sync \"$tmp\" || fail; " +
		"mv -fT -- \"$tmp\" " + path + " || fail; " +
		"trap - EXIT; echo " + Copied
	return []string{"/bin/sh", "-c", script, "sh", strconv.Itoa(len(l.Data))}
}

// Copied is what Command writes last when the box has the new login.
const Copied = "copied"
