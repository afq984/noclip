package boxes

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
	folderEntries = 20000
	folderPage    = 200
)

type FolderRequest struct {
	Folder      string
	Create      bool
	Name        string
	Files       bool
	Hidden      bool
	After       string
	Bind        *BindRules // check the folder for a bind mount instead of listing it
	skipLookups bool
}

type folderRow struct {
	Name     string `json:"name"`
	To       string `json:"to,omitempty"`
	File     bool   `json:"file,omitempty"`
	Size     *int64 `json:"size,omitempty"`
	Modified *int64 `json:"modified,omitempty"`
	Dead     bool   `json:"dead,omitempty"`
}

type FolderPage struct {
	Path        string      `json:"path,omitempty"`
	Folder      string      `json:"folder"`
	From        string      `json:"from,omitempty"`
	Rows        []folderRow `json:"rows"`
	Total       *int        `json:"total,omitempty"`
	Hidden      int         `json:"hidden"`
	Left        int         `json:"left"`
	Next        string      `json:"next,omitempty"`
	lookupsSlow bool
	Cut         bool        `json:"cut,omitempty"`
	Bind        *BindFolder `json:"bind,omitempty"`
}

func readableName(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func validPart(s string) bool {
	return s != "" && s != "." && s != ".." && len(s) <= 255 && !strings.Contains(s, "/") && readableName(s)
}

func (q FolderRequest) path(home string) string {
	if q.Folder == "~" {
		return home
	}
	if filepath.IsAbs(q.Folder) {
		return q.Folder
	}
	if q.Folder == "" {
		return home
	}
	// Keep the kernel's link semantics even for a pasted link/../path.
	return home + "/" + strings.TrimPrefix(q.Folder, "~/")
}

func folderWhy(err error) string {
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

func realFolder(fd int) (string, error) {
	path, err := os.Readlink(fdPath(fd))
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) || !readableName(path) || len(path) >= 4096 {
		return "", unix.EINVAL
	}
	return path, nil
}

// The only use of the requested path is to acquire the directory.
// The real name is for display, never for opening or creating.
func (q FolderRequest) run(paths folderRoots, claim func(folderID) folderGrant) (FolderPage, error) {
	home := paths[0].Home
	asked := q.path(home)
	e := &FolderError{Folder: homeShort(asked, home)}
	var page FolderPage
	fail := func(err error) (FolderPage, error) {
		if why := folderWhy(err); why != "" {
			e.Why = why
			return FolderPage{}, e
		}
		return FolderPage{}, err
	}
	fd, err := openPath(unix.AT_FDCWD, asked)
	if err != nil {
		return fail(err)
	}
	defer unix.Close(fd)
	id, err := identify(fd)
	if err != nil {
		return fail(err)
	}
	grant := claim(id)
	if !grant.OK {
		e.Why = "busy"
		return page, e
	}
	real, err := realFolder(fd)
	if err != nil {
		return fail(err)
	}
	short := HomeShort(home)
	e.Folder = short(real)
	if e.Folder != short(filepath.Clean(asked)) {
		e.From = short(filepath.Clean(asked))
	}
	private, err := paths.private()
	if err != nil {
		return fail(err)
	}
	if err := private.check(fd, real, e); err != nil {
		return fail(err)
	}
	page.Folder, page.From = e.Folder, e.From
	if q.Bind != nil {
		if page.Bind, err = bindable(*q.Bind, fd, real, e, short); err != nil {
			return fail(err)
		}
		return page, nil
	}
	if q.Create {
		if !validPart(q.Name) || len(filepath.Join(real, q.Name)) >= 4096 {
			e.Why = "bad_name"
			return FolderPage{}, e
		}
		if err := unix.Mkdirat(fd, q.Name, 0777); err != nil {
			return fail(err)
		}
		page.Folder = filepath.Join(e.Folder, q.Name)
		return page, nil
	}
	dir, err := unix.Openat(fd, ".", unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fail(err)
	}
	f := os.NewFile(uintptr(dir), fdPath(dir))
	defer f.Close()
	entries, err := f.ReadDir(folderEntries + 1)
	if err != nil && err != io.EOF {
		return fail(err)
	}
	q.skipLookups = grant.SkipLookups
	if q.Files {
		page.Path = real
	}
	page.fill(fd, entries, short, q, private)
	return page, nil
}

func (r *folderRow) metadata(st *unix.Stat_t) {
	r.File = true
	modified := time.Unix(st.Mtim.Unix()).UnixMilli()
	r.Size, r.Modified = &st.Size, &modified
}

// A file link can lead into a private folder. Check the parent and make
// sure the file there is still the one pinned by the link lookup.
func (protected privateFolders) publicFile(path string, file *unix.Stat_t) bool {
	dir := filepath.Dir(path)
	parent, err := openPath(unix.AT_FDCWD, dir)
	if err != nil {
		return false
	}
	defer unix.Close(parent)
	var st unix.Stat_t
	return unix.Fstatat(parent, filepath.Base(path), &st, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		st.Dev == file.Dev && st.Ino == file.Ino && protected.check(parent, dir, &FolderError{}) == nil
}

// An empty row is left out. The picker silently ignores non-folder links.
func (protected privateFolders) link(fd int, name string, files bool) folderRow {
	flags := uint64(unix.O_PATH | unix.O_CLOEXEC)
	if !files {
		flags |= unix.O_DIRECTORY
	}
	link, err := unix.Openat2(fd, name, &unix.OpenHow{Flags: flags, Resolve: unix.RESOLVE_NO_MAGICLINKS})
	if err != nil {
		if !files {
			return folderRow{Name: name}
		}
		// NO_MAGICLINKS also returns ELOOP for working /proc links.
		// Only call it a loop if a normal stat agrees.
		if err == unix.ELOOP && unix.Fstatat(fd, name, &unix.Stat_t{}, 0) != unix.ELOOP {
			return folderRow{}
		}
		if err == unix.ENOENT || err == unix.ENOTDIR || err == unix.ELOOP {
			return folderRow{Name: name, Dead: true}
		}
		return folderRow{}
	}
	defer unix.Close(link)
	path, err := realFolder(link)
	if err != nil {
		return folderRow{}
	}
	row := folderRow{Name: name, To: path}
	if files {
		var st unix.Stat_t
		if unix.Fstat(link, &st) != nil {
			return folderRow{}
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
		case unix.S_IFREG:
			if !protected.publicFile(path, &st) {
				return folderRow{}
			}
			row.metadata(&st)
		default:
			return folderRow{}
		}
	}
	return row
}

// Only stat ordinary files on this page. Never follow a link substituted
// between ReadDir and this lookup.
var fileMetadata = func(fd int, name string) folderRow {
	var st unix.Stat_t
	if unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return folderRow{}
	}
	row := folderRow{Name: name}
	row.metadata(&st)
	return row
}

func (page *FolderPage) fill(fd int, entries []os.DirEntry, short func(string) string, q FolderRequest, private privateFolders) {
	if len(entries) > folderEntries {
		entries = entries[:folderEntries]
		page.Cut = true
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return compareNames(a.Name(), b.Name()) })
	page.Rows = []folderRow{}
	total, budget := 0, 256<<10
	// A single lookup can block forever. Leave the blocked goroutine to
	// the worker process and finish the ordinary entries on this thread.
	var deadline <-chan time.Time
	result := make(chan folderRow, 1)
	lookup := func(name string, read func(int, string) folderRow, fallback folderRow) folderRow {
		if q.skipLookups || page.lookupsSlow {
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
			page.lookupsSlow = true
			return fallback
		}
	}
	link := func(fd int, name string) folderRow { return private.link(fd, name, q.Files) }
	// Keep at most a page and one lookahead per group, even for long targets.
	type candidate struct {
		row    folderRow
		cursor string
	}
	var dirs, files []candidate
	for _, d := range entries {
		row := folderRow{Name: d.Name()}
		group, prefix := &dirs, ""
		if q.Files {
			prefix = "d/"
		}
		switch {
		case d.Type()&os.ModeSymlink != 0:
			row = lookup(d.Name(), link, folderRow{})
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
		if !readableName(row.Name) {
			page.Left++
			continue
		}
		if !q.Hidden && strings.HasPrefix(row.Name, ".") {
			page.Hidden++
			continue
		}
		total++
		if len(*group) > folderPage {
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
		if i == folderPage {
			page.Next = last
			break
		}
		row := item.row
		if row.File && row.To == "" {
			row = lookup(row.Name, fileMetadata, row)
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
