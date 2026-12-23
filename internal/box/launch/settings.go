package launch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// Settings are one box's settings. The hub writes them, atomically, to
// $XDG_CONFIG_HOME/noclip/boxes/<id>.json (folder 0700, file 0600); the
// launcher only reads them. Every field is required.
type Settings struct {
	// Program is the versioned file name of the box process in the
	// box-programs folder.
	Program string `json:"program"`
	// Harnesses names the harnesses the box gets (Config.Harnesses).
	Harnesses []string `json:"harnesses"`
	// Picks are folders the user picked. Not yet implemented: it must be
	// empty.
	Picks []string `json:"picks"`
	// State is the hub's effective state folder; the box's journals are in
	// State/boxes/<id>.
	State string `json:"state"`
	// Protect lists the hub's other effective paths no mount may reach, such as
	// its configuration file, admin and HTTP sockets, web assets and herdr's
	// socket, including non-default ones.
	Protect []string `json:"protect"`
}

// maxSettings is the largest settings file the launcher reads.
const maxSettings = 1 << 20

// ReadSettings reads box id's settings from configHome ($XDG_CONFIG_HOME):
// noclip/boxes/<id>.json. Below configHome it follows no link. It refuses a
// folder or file that others can read or that the user doesn't own, a file
// over 1 MiB, and fields that are missing, null, repeated or unknown.
func ReadSettings(configHome, id string) (Settings, error) {
	var s Settings
	if !ValidID(id) {
		return s, fmt.Errorf("invalid box ID %q", id)
	}
	path, err := readPrivate(configHome, &s, fmt.Sprintf("box %s settings", id), "noclip", "boxes", id+".json")
	if err != nil {
		return s, err
	}
	if len(s.Picks) > 0 {
		// Allowing them needs a startup check of what a running box really has
		// mounted: the hub now compares only the mounts that every box shares.
		return s, fmt.Errorf("%s: picked folders are not yet implemented", path)
	}
	return s, nil
}

// readPrivate reads the JSON file configHome/names... into v, a pointer to a
// struct, and returns its path. Below configHome it follows no link. It
// refuses a folder or file that others can read or that the user doesn't own
// (the noclip folder itself aside), a file over 1 MiB, and fields that are
// missing, null, repeated or unknown: every field of v is required.
func readPrivate(configHome string, v any, what string, names ...string) (string, error) {
	if err := cleanAbs("configuration folder", configHome); err != nil {
		return "", err
	}
	dir, err := unix.Open(configHome, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", fmt.Errorf("%s: %w", configHome, err)
	}
	defer func() { unix.Close(dir) }()
	path := configHome
	for i, name := range names {
		path += "/" + name
		flags, kind := unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, uint32(unix.S_IFREG)
		if i < len(names)-1 {
			flags, kind = flags|unix.O_DIRECTORY, unix.S_IFDIR
		}
		next, err := unix.Openat(dir, name, flags, 0)
		if err == unix.ELOOP || err == unix.ENOTDIR {
			return "", fmt.Errorf("%s must not be a link", path)
		}
		if err != nil {
			return "", fmt.Errorf("%s: %w", what, err)
		}
		unix.Close(dir)
		dir = next
		var st unix.Stat_t
		if err := unix.Fstat(dir, &st); err != nil {
			return "", err
		}
		if st.Mode&unix.S_IFMT != kind {
			return "", fmt.Errorf("%s has the wrong type", path)
		}
		if name != "noclip" && (st.Uid != uint32(os.Getuid()) || st.Mode&0077 != 0) {
			return "", fmt.Errorf("%s must be the user's own and private", path)
		}
	}
	f := os.NewFile(uintptr(dir), path)
	dir = -1
	b, err := io.ReadAll(io.LimitReader(f, maxSettings+1))
	f.Close()
	if err != nil {
		return "", err
	}
	if len(b) > maxSettings {
		return "", fmt.Errorf("%s is larger than %d bytes", path, maxSettings)
	}
	fields, err := objectFields(b)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	var want []string
	t := reflect.TypeOf(v).Elem()
	for i := range t.NumField() {
		want = append(want, t.Field(i).Tag.Get("json"))
	}
	slices.Sort(want)
	var missing []string
	for _, k := range want {
		if v, ok := fields[k]; !ok || string(bytes.TrimSpace(v)) == "null" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("%s lacks %s", path, strings.Join(missing, ", "))
	}
	for k := range fields {
		if !slices.Contains(want, k) {
			return "", fmt.Errorf("%s has unknown field %q", path, k)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return path, nil
}

// objectFields splits a JSON object into its fields, refusing a repeated
// key, which encoding/json would let replace the first, and anything after
// the object.
func objectFields(b []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("not a JSON object: %v", err)
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if _, ok := fields[key]; ok {
			return nil, fmt.Errorf("field %q appears twice", key)
		}
		fields[key] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data after the object")
	}
	return fields, nil
}
