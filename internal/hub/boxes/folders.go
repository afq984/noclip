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
	Folder    string
	Create    bool
	Name      string
	Hidden    bool
	After     string
	Bind      *BindRules // check the folder for a bind mount instead of listing it
	skipLinks bool
}

type folderRow struct {
	Name string `json:"name"`
	To   string `json:"to,omitempty"`
}

type FolderPage struct {
	Folder    string      `json:"folder"`
	From      string      `json:"from,omitempty"`
	Rows      []folderRow `json:"rows"`
	Total     *int        `json:"total,omitempty"`
	Hidden    int         `json:"hidden"`
	Left      int         `json:"left"`
	Next      string      `json:"next,omitempty"`
	linksSlow bool
	Cut       bool        `json:"cut,omitempty"`
	Bind      *BindFolder `json:"bind,omitempty"`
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
	if err := paths.check(fd, real, e); err != nil {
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
	q.skipLinks = grant.SkipLinks
	page.fill(fd, entries, short, q)
	return page, nil
}

func (page *FolderPage) fill(fd int, entries []os.DirEntry, short func(string) string, q FolderRequest) {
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
	type destination struct {
		path string
		dir  bool
	}
	links := make(chan destination, 1)
	for _, d := range entries {
		row := folderRow{Name: d.Name()}
		switch {
		case d.Type()&os.ModeSymlink != 0:
			if q.skipLinks || page.linksSlow {
				page.Left++
				continue
			}
			if deadline == nil {
				deadline = time.After(time.Second)
			}
			go func() {
				link, err := openPath(fd, d.Name())
				if err != nil {
					links <- destination{}
					return
				}
				target, _ := realFolder(link)
				unix.Close(link)
				links <- destination{target, true}
			}()
			select {
			case target := <-links:
				if !target.dir {
					continue
				}
				if target.path == "" {
					page.Left++
					continue
				}
				row.To = short(target.path)
			case <-deadline:
				page.linksSlow = true
				page.Left++
				continue
			}
		case !d.IsDir():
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
		if page.Next != "" || compareNames(row.Name, q.After) <= 0 {
			continue
		}
		// A page of long, JSON-escaped link targets could fill the whole
		// outbound queue. Retain only the rows going into this reply.
		encoded, _ := json.Marshal(row)
		budget -= len(encoded) + 1
		if len(page.Rows) == folderPage || budget < 0 {
			page.Next = page.Rows[len(page.Rows)-1].Name
			continue
		}
		page.Rows = append(page.Rows, row)
	}
	if !page.Cut {
		page.Total = &total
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
