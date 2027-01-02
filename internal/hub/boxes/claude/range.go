package claude

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"golang.org/x/sys/unix"
)

// Bounds on one read of a session file.
const (
	RangeBound = RowBound + 1 // the bytes read: the longest row, and the byte before it
	RangeFrame = 256          // what the report adds around them
)

// Ops are what noclip-ops does in a box for this package. A session's file is read where it is, and
// the hub parses it.
var Ops = []ops.Served{ranges}

// rangeOf asks for at most N bytes at Off of a session's file.
type rangeOf struct {
	Session string
	Off, N  int64
}

func (q rangeOf) valid() bool { return validUUID(q.Session) && validRange(q.Off, q.N) }

// ranges reads from the file SESSION.jsonl in a folder of HOME/.claude/projects. It opens the file
// once, so a rename can't mix two files, and reads it twice, so a rewrite in place shows. An append
// changes neither.
var ranges = ops.Func[rangeOf, Range]{Name: "claude.range", Errors: []error{ErrStart, ErrRange},
	Do: func(ctx context.Context, home string, q rangeOf) (Range, error) {
		if !path.IsAbs(home) || path.Clean(home) != home || !q.valid() {
			return Range{}, ErrStart
		}
		file, err := find(home, q.Session)
		if err != nil {
			// Not %w: a folder that goes meanwhile doesn't say that the session has no file.
			return Range{}, fmt.Errorf("claude: can't look for the session's file: %v", err)
		}
		if file == "" {
			return Range{}, nil
		}
		f, err := jsonl.OpenRegular(file)
		if err != nil {
			return Range{}, fmt.Errorf("claude: can't open the session's file: %v", err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return Range{}, err
		}
		st := info.Sys().(*syscall.Stat_t)
		data, err := readTwice(ctx, f, q.Off, min(q.N, max(0, info.Size()-q.Off)))
		if err != nil {
			return Range{}, err
		}
		return Range{ID: fmt.Sprintf("%d:%d", st.Dev, st.Ino), Size: info.Size(), Data: data}, nil
	}}

// ReadRange reads the n bytes at off of a session's file at p. The range is short only where the
// file ends. Its ID is empty only if every place that the file could be was looked at.
func ReadRange(ctx context.Context, p ops.Place, session string, off, n int64) (Range, error) {
	q := rangeOf{session, off, n}
	if !q.valid() {
		return Range{}, ErrStart
	}
	f := ranges
	f.Most = int32(base64.StdEncoding.EncodedLen(int(n))) + answerFrame
	r, err := f.At(ctx, p, q)
	if err != nil {
		return Range{}, err
	}
	// It can be a box's word.
	if r.ID == "" && r.Size == 0 && len(r.Data) == 0 {
		return Range{}, nil
	}
	if !rangeID.MatchString(r.ID) || r.Size < 0 || int64(len(r.Data)) != min(n, max(0, r.Size-off)) {
		return Range{}, ErrRange
	}
	return r, nil
}

// answerFrame is what a box's answer can have around the bytes, which are in base64, or for an error.
const answerFrame = 4 << 10

var rangeID = regexp.MustCompile(`^[0-9]{1,20}:[0-9]{1,20}$`)

// find returns the path of a session's file, or "" if there's none. Links are followed: in a box
// they lead to what the box has. Two folders holding different files are an error. So is an entry of
// projects that can't be listed or searched, unless the file is found.
func find(home, session string) (string, error) {
	dir := home
	for _, name := range []string{".claude", "projects"} {
		if _, err := os.Stat(dir); err != nil {
			return "", err
		}
		dir = filepath.Join(dir, name)
		if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var file string
	var found os.FileInfo
	var hidden error
	for _, e := range entries {
		folder := filepath.Join(dir, e.Name())
		info, err := os.Stat(folder)
		if err != nil { // closed, or a link that doesn't resolve
			hidden = err
			continue
		}
		if !info.IsDir() {
			continue
		}
		at := filepath.Join(folder, session+".jsonl")
		if _, err := os.Lstat(at); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				err = unix.Access(folder, unix.R_OK)
			}
			hidden = cmp.Or(err, hidden)
			continue
		}
		if info, err = os.Stat(at); err != nil {
			return "", err
		}
		if found != nil && !os.SameFile(found, info) {
			return "", errors.New("two files")
		}
		file, found = at, info
	}
	if file == "" {
		return "", hidden
	}
	return file, nil
}

// readTwice reads the n bytes at off, and again to see that they are still the same.
func readTwice(ctx context.Context, f io.ReaderAt, off, n int64) ([]byte, error) {
	read := func(b []byte, at int64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		got, err := f.ReadAt(b, at)
		if got == len(b) {
			return nil
		}
		if err == io.EOF {
			return ErrRange // cut short
		}
		return err
	}
	data, again := make([]byte, n), make([]byte, min(n, 64<<10))
	if err := read(data, off); err != nil {
		return nil, err
	}
	for at := int64(0); at < n; at += int64(len(again)) {
		again = again[:min(int64(len(again)), n-at)]
		if err := read(again, off+at); err != nil {
			return nil, err
		}
		if !bytes.Equal(again, data[at:at+int64(len(again))]) {
			return nil, ErrRange
		}
	}
	return data, nil
}

// rangeScript prints at most N bytes at OFF of the file SESSION.jsonl in
// HOME/.claude/projects, in the form ParseRange reads:
//
//	noclip-range 1 missing            only if every place it could be was looked at
//	noclip-range 1 DEVICE:INODE SIZE  then the bytes, a newline and
//	end SHA256                        of the same bytes, read a second time
//
// It opens the file once, so a rename can't mix two files, and the second
// read shows a rewrite in place during the first. An append changes neither.
// Links resolve in the box. Two folders holding different files, a file that
// isn't regular, and any failed tool fail the run. So does an entry of
// projects that can't be listed or searched, unless the file is found.
const rangeScript = `exec 2>/dev/null
set -o pipefail
p=$1 name=$2.jsonl off=$3 n=$4 nl=$'\n' file= hidden=
missing() { echo 'noclip-range 1 missing'; exit; }
for c in .claude projects; do
	names=$(ls -A -- "$p/") || exit 1
	case "$nl$names$nl" in *"$nl$c$nl"*) p=$p/$c ;; *) missing ;; esac
done
names=$(ls -A -- "$p/") || exit 1
shopt -s nullglob dotglob
set -- "$p"/*
(($#)) || [ -z "$names" ] || exit 1
for d; do
	if [ -d "$d" ] && [ -x "$d" ]; then
		[ -e "$d/$name" ] || [ -L "$d/$name" ] || { [ -r "$d" ] || hidden=1; continue; }
		[ -z "$file" ] || [ "$file" -ef "$d/$name" ] || exit 1
		file=$d/$name
	elif [ -d "$d" ] || ! [ -e "$d" ]; then hidden=1 # closed, or a link that doesn't resolve
	fi
done
[ -n "$file$hidden" ] || missing
[ -f "$file" ] && exec 3<"$file" && st=$(stat -c '%d:%i %s' - <&3) || exit 1
len=$((${st#* } - off))
((len > 0)) || len=0
((len < n)) || len=$n
body() { dd if=/proc/self/fd/3 bs=64K iflag=skip_bytes,count_bytes skip="$off" count="$len" status=none; }
printf 'noclip-range 1 %s\n' "$st"
body && sum=$(body | sha256sum) && printf '\nend %s\n' "${sum%% *}"`

func validRange(off, n int64) bool {
	return off >= 0 && n >= 1 && n <= RangeBound && off <= math.MaxInt64-n
}

// RangeCommand reads the n bytes at off of a session's file, in a box whose
// home is home.
func RangeCommand(home, session string, off, n int64) (client.Command, error) {
	if !path.IsAbs(home) || path.Clean(home) != home || !validUUID(session) || !validRange(off, n) {
		return client.Command{}, ErrStart
	}
	return client.Command{Args: []string{"/bin/bash", "-c", rangeScript, "noclip-range", home, session,
		strconv.FormatInt(off, 10), strconv.FormatInt(n, 10)}, Env: []string{"PATH=" + boxPath, "LC_ALL=C"}, Dir: "/"}, nil
}

// Range is one read of a session file: which file it was, how long it was,
// and the bytes. ID is empty if the session has no file.
type Range = adapter.Range

// ErrRange reports a range helper's report that can't be used: it is cut or
// malformed, or the file changed under the read.
var ErrRange = errors.New("claude: unusable file range")

var rangeHead = regexp.MustCompile(`^noclip-range 1 ([0-9]+:[0-9]+) (0|[1-9][0-9]*)$`)

// ParseRange reads the whole report of RangeCommand(…, off, n). A range is
// short only where the file ends.
func ParseRange(out []byte, off, n int64) (Range, error) {
	if !validRange(off, n) {
		return Range{}, ErrRange
	}
	if string(out) == "noclip-range 1 missing\n" {
		return Range{}, nil
	}
	head, body, _ := bytes.Cut(out, []byte("\n"))
	m := rangeHead.FindSubmatch(head)
	if m == nil {
		return Range{}, ErrRange
	}
	size, err := strconv.ParseInt(string(m[2]), 10, 64)
	want := min(n, max(0, size-off))
	if err != nil || int64(len(body)) < want || string(body[want:]) != fmt.Sprintf("\nend %x\n", sha256.Sum256(body[:want])) {
		return Range{}, ErrRange
	}
	return Range{string(m[1]), size, body[:want]}, nil
}
