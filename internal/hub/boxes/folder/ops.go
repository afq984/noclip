package folder

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"golang.org/x/sys/unix"
)

// Query asks for one page of a folder of a box.
type Query struct {
	Folder, After string
	Files, Hidden bool
}

// Listed is the page, or why there's none.
type Listed struct {
	Page Page
	Why  string // missing, not_folder or no_access, with Page.Folder what was asked for
}

// List runs in a box. The box sees only what it has, so it keeps nothing out of its listings.
var List = ops.Func[Query, Listed]{Name: "folder.list", Do: list, Most: 1 << 20}

// Ops are what noclip-ops serves of this package.
var Ops = []ops.Served{List}

func list(_ context.Context, home string, q Query) (Listed, error) {
	homes := Homes(home)
	short := func(path string) string { return Short(path, homes...) }
	asked := Resolve(home, q.Folder)
	var page Page
	refused := func(err error) (Listed, error) {
		if why := Why(err); why != "" {
			return Listed{Page{Folder: short(asked)}, why}, nil
		}
		return Listed{}, err
	}
	fd, err := Open(unix.AT_FDCWD, asked)
	if err != nil {
		return refused(err)
	}
	defer unix.Close(fd)
	real, shown, from, err := Names(fd, asked, short)
	if err != nil {
		return refused(err)
	}
	page.Folder, page.From = shown, from
	if q.Files {
		page.Path = real
	}
	all := func(string, *unix.Stat_t) bool { return true }
	if err := page.Read(fd, short, Options{Files: q.Files, Hidden: q.Hidden, After: q.After}, all); err != nil {
		return refused(err)
	}
	return Listed{Page: page}, nil
}

// Sound says whether an answer is one that List could have given to q. A box can answer anything.
func (l Listed) Sound(q Query) bool {
	name := func(s string, most int) bool { return len(s) <= most && Readable(s) }
	p := l.Page
	if p.Folder == "" || !name(p.Folder, 8192) || !name(p.From, 8192) || !name(p.Next, 2+255) ||
		p.Path != "" && (!filepath.IsAbs(p.Path) || !name(p.Path, 4096)) || len(p.Rows) > PageRows ||
		q.Files && l.Why == "" && p.Path == "" || // the app builds a file's path from it
		p.Total != nil && *p.Total < 0 || p.Hidden < 0 || p.Left < 0 ||
		!slices.Contains([]string{"", "missing", "not_folder", "no_access"}, l.Why) {
		return false
	}
	bytes := 0
	for _, r := range p.Rows {
		if !ValidPart(r.Name) || !name(r.To, 8192) || r.Size != nil && *r.Size < 0 {
			return false
		}
		bytes += len(r.Name) + len(r.To)
	}
	return bytes <= rowBytes
}
