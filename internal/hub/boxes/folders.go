package boxes

import (
	"path/filepath"

	"github.com/afq984/noclip/internal/hub/boxes/folder"
	"golang.org/x/sys/unix"
)

const (
	folderEntries = folder.Entries
	folderPage    = folder.PageRows
)

type FolderRequest struct {
	Folder string
	Create bool
	Name   string
	Files  bool
	Hidden bool
	After  string
	Bind   *BindRules // check the folder for a bind mount instead of listing it
}

type folderRow = folder.Row

type FolderPage struct {
	folder.Page
	Bind *BindFolder `json:"bind,omitempty"`
}

func (q FolderRequest) path(home string) string { return folder.Resolve(home, q.Folder) }

// The only use of the requested path is to acquire the directory.
// The real name is for display, never for opening or creating.
func (q FolderRequest) run(paths folderRoots, claim func(folderID) folderGrant) (FolderPage, error) {
	home := paths[0].Home
	asked := q.path(home)
	e := &FolderError{Folder: homeShort(asked, home)}
	var page FolderPage
	fail := func(err error) (FolderPage, error) {
		if why := folder.Why(err); why != "" {
			e.Why = why
			return FolderPage{}, e
		}
		return FolderPage{}, err
	}
	fd, err := folder.Open(unix.AT_FDCWD, asked)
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
	short := HomeShort(home)
	real, shown, from, err := folder.Names(fd, asked, short)
	if err != nil {
		return fail(err)
	}
	e.Folder, e.From = shown, from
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
		if !folder.ValidPart(q.Name) || len(filepath.Join(real, q.Name)) >= 4096 {
			e.Why = "bad_name"
			return FolderPage{}, e
		}
		if err := unix.Mkdirat(fd, q.Name, 0777); err != nil {
			return fail(err)
		}
		page.Folder = filepath.Join(e.Folder, q.Name)
		return page, nil
	}
	if q.Files {
		page.Path = real
	}
	o := folder.Options{Files: q.Files, Hidden: q.Hidden, After: q.After, SkipLookups: grant.SkipLookups}
	if err := page.Read(fd, short, o, private.publicFile); err != nil {
		return fail(err)
	}
	return page, nil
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
