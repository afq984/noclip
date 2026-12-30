// Package folder lists one folder of a home for the app: Host's, or a box's when noclip-ops runs it
// there. What a place keeps out of its own listings is the caller's.
package folder

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	Entries  = 20000 // of a folder, which are looked at
	PageRows = 200
	rowBytes = 256 << 10 // of a page's rows, as JSON
)

type Row struct {
	Name     string `json:"name"`
	To       string `json:"to,omitempty"`
	File     bool   `json:"file,omitempty"`
	Size     *int64 `json:"size,omitempty"`
	Modified *int64 `json:"modified,omitempty"`
	Dead     bool   `json:"dead,omitempty"`
}

type Page struct {
	Path   string `json:"path,omitempty"`
	Folder string `json:"folder"`
	From   string `json:"from,omitempty"`
	Rows   []Row  `json:"rows"`
	Total  *int   `json:"total,omitempty"`
	Hidden int    `json:"hidden"`
	Left   int    `json:"left"`
	Next   string `json:"next,omitempty"`
	Cut    bool   `json:"cut,omitempty"`
	// Slow says that a lookup didn't return. Its goroutine is left to the process.
	Slow bool `json:"-"`
}

// Options are what of a folder a page has.
type Options struct {
	Files, Hidden bool
	After         string
	SkipLookups   bool
}

// Public says whether a file that a link leads to may be shown.
type Public func(path string, file *unix.Stat_t) bool

// Readable says that a name can be shown and sent back.
func Readable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// ValidPart says that s is the name of one entry.
func ValidPart(s string) bool {
	return s != "" && s != "." && s != ".." && len(s) <= 255 && !strings.Contains(s, "/") && Readable(s)
}

// Resolve is the path that asked means in home: all of it where it is absolute.
func Resolve(home, asked string) string {
	if asked == "~" || asked == "" {
		return home
	}
	if filepath.IsAbs(asked) {
		return asked
	}
	// Keep the kernel's link semantics even for a pasted link/../path.
	return home + "/" + strings.TrimPrefix(asked, "~/")
}

// Open holds a folder.
func Open(dir int, path string) (int, error) {
	return unix.Openat2(dir, path, &unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_MAGICLINKS})
}

// Short is path with the home it is in written ~, as the app shows it.
func Short(path string, homes ...string) string {
	for _, home := range homes {
		if path == home {
			return "~"
		}
		if rest, ok := strings.CutPrefix(path, home+"/"); ok {
			return "~/" + rest
		}
	}
	return path
}

// Homes are home, and where its links lead if that is elsewhere.
func Homes(home string) []string {
	homes := []string{filepath.Clean(home)}
	if real, err := filepath.EvalSymlinks(home); err == nil && real != homes[0] {
		homes = append(homes, real)
	}
	return homes
}

// Names are those of the held folder that was asked for as asked: its real path, how the app shows
// it, and how it shows what was asked where that led elsewhere.
func Names(fd int, asked string, short func(string) string) (real, folder, from string, err error) {
	if real, err = Real(fd); err != nil {
		return "", "", "", err
	}
	if folder = short(real); folder != short(filepath.Clean(asked)) {
		from = short(filepath.Clean(asked))
	}
	return real, folder, from, nil
}

// Read puts a page of the held folder into page.
func (page *Page) Read(fd int, short func(string) string, o Options, public Public) error {
	dir, err := unix.Openat(fd, ".", unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(dir), fdPath(dir))
	defer f.Close()
	entries, err := f.ReadDir(Entries + 1)
	if err != nil && err != io.EOF {
		return err
	}
	page.Fill(fd, entries, short, o, public)
	return nil
}

// Why is the word for an error that the user can do something about, or "".
func Why(err error) string {
	switch {
	case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENAMETOOLONG):
		return "missing"
	case errors.Is(err, unix.ENOTDIR):
		return "not_folder"
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM), errors.Is(err, unix.EROFS):
		return "no_access"
	case errors.Is(err, unix.EEXIST):
		return "exists"
	case errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		return "full"
	}
	return ""
}

func fdPath(fd int) string { return fmt.Sprintf("/proc/self/fd/%d", fd) }

// Real is the path of a held folder.
func Real(fd int) (string, error) {
	path, err := os.Readlink(fdPath(fd))
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) || !Readable(path) || len(path) >= 4096 {
		return "", unix.EINVAL
	}
	return path, nil
}

func (r *Row) metadata(st *unix.Stat_t) {
	r.File = true
	modified := time.Unix(st.Mtim.Unix()).UnixMilli()
	r.Size, r.Modified = &st.Size, &modified
}

// An empty row is left out. The picker silently ignores non-folder links.
func link(fd int, name string, files bool, public Public) Row {
	flags := uint64(unix.O_PATH | unix.O_CLOEXEC)
	if !files {
		flags |= unix.O_DIRECTORY
	}
	at, err := unix.Openat2(fd, name, &unix.OpenHow{Flags: flags, Resolve: unix.RESOLVE_NO_MAGICLINKS})
	if err != nil {
		if !files {
			return Row{Name: name}
		}
		// NO_MAGICLINKS also returns ELOOP for working /proc links.
		// Only call it a loop if a normal stat agrees.
		if err == unix.ELOOP && unix.Fstatat(fd, name, &unix.Stat_t{}, 0) != unix.ELOOP {
			return Row{}
		}
		if err == unix.ENOENT || err == unix.ENOTDIR || err == unix.ELOOP {
			return Row{Name: name, Dead: true}
		}
		return Row{}
	}
	defer unix.Close(at)
	path, err := Real(at)
	if err != nil {
		return Row{}
	}
	row := Row{Name: name, To: path}
	if files {
		var st unix.Stat_t
		if unix.Fstat(at, &st) != nil {
			return Row{}
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
		case unix.S_IFREG:
			if !public(path, &st) {
				return Row{}
			}
			row.metadata(&st)
		default:
			return Row{}
		}
	}
	return row
}

// Only stat ordinary files on this page. Never follow a link substituted
// between ReadDir and this lookup.
var Metadata = func(fd int, name string) Row {
	var st unix.Stat_t
	if unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return Row{}
	}
	row := Row{Name: name}
	row.metadata(&st)
	return row
}

// Fill puts a page of the entries of the held folder into page.
func (page *Page) Fill(fd int, entries []os.DirEntry, short func(string) string, q Options, public Public) {
	if len(entries) > Entries {
		entries = entries[:Entries]
		page.Cut = true
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return compareNames(a.Name(), b.Name()) })
	page.Rows = []Row{}
	total, budget := 0, rowBytes
	// A single lookup can block forever. Leave the blocked goroutine to
	// the worker process and finish the ordinary entries on this thread.
	var deadline <-chan time.Time
	result := make(chan Row, 1)
	lookup := func(name string, read func(int, string) Row, fallback Row) Row {
		if q.SkipLookups || page.Slow {
			return fallback
		}
		if deadline == nil {
			deadline = time.After(time.Second)
		}
		go func() { result <- read(fd, name) }()
		select {
		case row := <-result:
			return row
		case <-deadline:
			page.Slow = true
			return fallback
		}
	}
	linked := func(fd int, name string) Row { return link(fd, name, q.Files, public) }
	// Keep at most a page and one lookahead per group, even for long targets.
	type candidate struct {
		row    Row
		cursor string
	}
	var dirs, files []candidate
	for _, d := range entries {
		row := Row{Name: d.Name()}
		group, prefix := &dirs, ""
		if q.Files {
			prefix = "d/"
		}
		switch {
		case d.Type()&os.ModeSymlink != 0:
			row = lookup(d.Name(), linked, Row{})
			if row.Name == "" {
				page.Left++
				continue
			}
			if row.To != "" {
				row.To = short(row.To)
			} else if !q.Files {
				continue
			}
			if row.Dead || row.File {
				group, prefix = &files, "f/"
			}
		case d.IsDir():
		case !q.Files:
			continue
		case d.Type().IsRegular():
			row.File = true
			group, prefix = &files, "f/"
		default:
			page.Left++
			continue
		}
		if !Readable(row.Name) {
			page.Left++
			continue
		}
		if !q.Hidden && strings.HasPrefix(row.Name, ".") {
			page.Hidden++
			continue
		}
		total++
		if len(*group) > PageRows {
			continue
		}
		cursor := prefix + row.Name
		if compareNames(cursor, q.After) > 0 {
			*group = append(*group, candidate{row, cursor})
		}
	}
	if !page.Cut {
		page.Total = &total
	}
	last := ""
	for i, item := range append(dirs, files...) {
		if i == PageRows {
			page.Next = last
			break
		}
		row := item.row
		if row.File && row.To == "" {
			row = lookup(row.Name, Metadata, row)
			if row.Name == "" {
				total--
				page.Left++
				last = item.cursor
				continue
			}
		}
		encoded, _ := json.Marshal(row)
		budget -= len(encoded) + 1
		if budget < 0 {
			page.Next = last
			break
		}
		page.Rows = append(page.Rows, row)
		last = item.cursor
	}
}

// Compare decimal runs by value without converting them to machine integers.
// Break ties by spelling so that the last name is an unambiguous cursor.
func compareNames(a, b string) int {
	x, y := a, b
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	for len(x) > 0 && len(y) > 0 {
		if digit(x[0]) && digit(y[0]) {
			i, j := 1, 1
			for i < len(x) && digit(x[i]) {
				i++
			}
			for j < len(y) && digit(y[j]) {
				j++
			}
			m, n := strings.TrimLeft(x[:i], "0"), strings.TrimLeft(y[:j], "0")
			if len(m) != len(n) {
				return cmp.Compare(len(m), len(n))
			}
			if m != n {
				return strings.Compare(m, n)
			}
			x, y = x[i:], y[j:]
		} else {
			if x[0] != y[0] {
				return cmp.Compare(x[0], y[0])
			}
			x, y = x[1:], y[1:]
		}
	}
	return cmp.Or(strings.Compare(x, y), strings.Compare(a, b))
}
