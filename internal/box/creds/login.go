package creds

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/afq984/noclip/internal/box/harness"
	"github.com/afq984/noclip/internal/box/wire"
)

// maxLogin leaves room for the JSON envelope around one base64 input.
const maxLogin = (wire.MaxRequest - 128) / 4 * 3

// Login is a harness's login as it is on the host, to be copied into a box
// again. Its Data is a secret: it goes to the box and nowhere else.
type Login struct {
	Files []File
	// Gone are the harness's other login files, which the host doesn't have.
	// The box is not to have them either: they'd be of another login.
	Gone []string
}

type File struct {
	Path string // relative to the home, from the harness table
	Data []byte
}

// Read reads the harness's login on the host. Without one, it has no Files.
// It follows no link, and takes only regular files with one link. A file that is
// empty, changes while it is read, or is a .json file that isn't whole JSON is
// an error: its copy would replace a login that may work.
func Read(hostHome string, h Harness) (l Login, err error) {
	selected, err := selectLogins([]Harness{h})
	if err != nil {
		return l, err
	}
	size := 0
	_, err = copyLogins(hostHome, selected, func(path string, src *os.File) error {
		if src == nil {
			l.Gone = append(l.Gone, path)
			return nil
		}
		data, err := readWhole(path, src, path == selected[0].LoginMark)
		l.Files = append(l.Files, File{path, data})
		if size += len(data); err == nil && size > maxLogin {
			return wire.ErrSize
		}
		return err
	})
	if err != nil {
		return Login{}, err
	}
	return l, nil
}

func readWhole(path string, src *os.File, mark bool) ([]byte, error) {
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
	case len(data) == 0 && !mark:
		return nil, errors.New("the login file is empty")
	case after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) || int64(len(data)) != after.Size():
		return nil, errors.New("the login file changed while it was read")
	case strings.HasSuffix(path, ".json") && !json.Valid(data):
		return nil, errors.New("the login file isn't whole JSON")
	}
	return data, nil
}

// Lend writes the login into a new home of the hub's own, where the harness is asked something and
// then ended. What it would renew the login with is left empty, if that can be used only once.
func (l Login) Lend(home string, h Harness) error {
	entry, _ := harness.Lookup(string(h))
	for _, f := range l.Files {
		data := f.Data
		if entry.LoginRenews != "" {
			var all any
			d := json.NewDecoder(bytes.NewReader(data))
			d.UseNumber()
			if d.Decode(&all) != nil {
				return errors.New("the login file isn't whole JSON")
			}
			empty(all, entry.LoginRenews)
			var err error
			if data, err = json.Marshal(all); err != nil {
				return err
			}
		}
		path := filepath.Join(home, f.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			return err
		}
	}
	return nil
}

// empty empties what has the key, anywhere in v.
func empty(v any, key string) {
	switch v := v.(type) {
	case map[string]any:
		for k := range v {
			if k == key {
				v[k] = ""
			} else {
				empty(v[k], key)
			}
		}
	case []any:
		for _, x := range v {
			empty(x, key)
		}
	}
}

// Data is the input of Command: the files, one after the other.
func (l Login) Data() []byte {
	var all []byte
	for _, f := range l.Files {
		all = append(all, f.Data...)
	}
	return all
}

// Command is run in the box, attached, with Data as its input, to replace the
// box's login. It writes temporary files, and renames them onto the login files
// only if all of the input came. The last it writes says what came of it: Copied,
// or "failed", which leaves the old login as it was unless a second file's rename
// is what failed. No word means that nothing is known. Nothing else is written,
// so nothing of the login is.
func (l Login) Command() []string {
	// Only fixed relative paths from the harness table appear in the command.
	// The expected byte counts are passed as $1 and on.
	dir := filepath.Dir(l.Files[0].Path)
	script := "exec 2>/dev/null; umask 077; " +
		"fail() { echo failed; exit 1; }; " +
		// Some shells run an EXIT trap on a signal only by way of this.
		"trap 'exit 1' TERM HUP; " +
		"cd \"${HOME:?}\" || fail; " +
		"mkdir -p " + dir + " || fail; " +
		// A box killed during a copy leaves its files, with as much of a login
		// as had come. The hub runs one copy at a time, so none is in use.
		"rm -f -- " + dir + "/.noclip." + strings.Repeat("[A-Za-z0-9]", 6) + "; " +
		"trap 'rm -f -- " + dir + "/.noclip." + strings.Repeat("[A-Za-z0-9]", 6) + "' EXIT; "
	command := []string{"/bin/sh", "-c", "", "sh"}
	var rename string
	for i, f := range l.Files {
		path, tmp, size := f.Path, fmt.Sprintf("\"$tmp%d\"", i+1), fmt.Sprintf("\"$%d\"", i+1)
		script += fmt.Sprintf("tmp%d=$(mktemp %s/.noclip.XXXXXX) || fail; ", i+1, dir) +
			// head ends at the count, without the end of input.
			"head -c " + size + " > " + tmp + " || fail; " +
			"size=$(wc -c < " + tmp + " | tr -d '[:space:]') || fail; " +
			"[ \"$size\" = " + size + " ] || fail; " +
			// A FIFO or other non-regular destination must not be replaced
			// by a rename either. A link, broken or not, is replaced itself:
			// mv -fT treats the destination as a file, so a link to a
			// directory is replaced rather than moved into.
			"if [ -e " + path + " ] && [ ! -f " + path + " ] && [ ! -L " + path + " ]; then fail; fi; " +
			"chmod 0600 " + tmp + " || fail; " +
			"sync " + tmp + " || fail; "
		rename += "mv -fT -- " + tmp + " " + path + " || fail; "
		command = append(command, strconv.Itoa(len(f.Data)))
	}
	// In the other order than they come: Antigravity goes by whether the empty one of its pair is
	// there, so that one comes last and goes first, and a box killed between two steps has one of
	// the two logins whole.
	for _, path := range slices.Backward(l.Gone) {
		script += "if [ -d " + path + " ] && [ ! -L " + path + " ]; then fail; fi; "
		rename += "rm -f -- " + path + " || fail; "
	}
	command[2] = script + rename + "trap - EXIT; echo " + Copied
	return command
}

// Copied is what Command writes last when the box has the new login.
const Copied = "copied"
