package boxes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/folder"
	"golang.org/x/sys/unix"
)

func browseRoots(t *testing.T) folderRoots {
	return folderRoots{{Home: t.TempDir(), DataHome: t.TempDir(), ConfigHome: t.TempDir(), StateDir: t.TempDir()}}
}

func browse(t *testing.T, paths folderRoots, q FolderRequest, why string) FolderPage {
	t.Helper()
	p, err := q.run(paths, func(folderID) folderGrant { return folderGrant{OK: true} })
	if why == "" {
		check(t, err)
	} else if f, ok := errors.AsType[*FolderError](err); !ok || f.Why != why || p.Rows != nil {
		t.Fatalf("%+v: got %+v, %v, want %s", q, p, err, why)
	}
	return p
}

func TestFolderPages(t *testing.T) {
	paths := browseRoots(t)
	home := paths[0].Home
	for i := 401; i > 0; i-- {
		check(t, os.Mkdir(fmt.Sprintf("%s/d%d", home, i), 0700))
	}
	for _, name := range []string{".hidden", "bad\x7f", "bad\xff"} {
		check(t, os.Mkdir(home+"/"+name, 0700))
	}
	check(t, os.WriteFile(home+"/file", nil, 0600))
	check(t, os.Symlink("file", home+"/link"))
	check(t, os.Symlink("missing", home+"/dangling"))
	check(t, unix.Mkfifo(home+"/pipe", 0600))
	q := FolderRequest{}
	for i, want := range []int{200, 200, 1} {
		p := browse(t, paths, q, "")
		if len(p.Rows) != want || *p.Total != 401 || p.Hidden != 1 || p.Left != 2 || p.Cut || (p.Next == "") != (i == 2) {
			t.Fatal(p)
		}
		for j, row := range p.Rows {
			if row.Name != fmt.Sprintf("d%d", i*200+j+1) {
				t.Fatal(row)
			}
		}
		q.After = p.Next
		if i == 0 {
			check(t, os.Remove(home+"/d200"))
			check(t, os.Mkdir(home+"/d02", 0700))
		}
	}
	p := browse(t, paths, FolderRequest{Hidden: true}, "")
	if *p.Total != 402 || p.Hidden != 0 || p.Rows[0].Name != ".hidden" || p.Rows[2].Name != "d02" {
		t.Fatal(p)
	}
}

func TestFolderCreate(t *testing.T) {
	paths := browseRoots(t)
	home := paths[0].Home
	check(t, os.WriteFile(home+"/file", nil, 0600))
	check(t, os.Symlink("missing", home+"/dangling"))
	for _, name := range []string{"", ".", "..", "a/b", "/", "a\n", "a\x00", "\x80", strings.Repeat("é", 128)} {
		browse(t, paths, FolderRequest{Create: true, Name: name}, "bad_name")
	}
	for _, name := range []string{".one", strings.Repeat("a", 255)} {
		q := FolderRequest{Create: true, Name: name}
		if got := browse(t, paths, q, ""); got.Folder != "~/"+name {
			t.Fatal(got)
		}
		browse(t, paths, q, "exists")
	}
	for _, name := range []string{"file", "dangling"} {
		browse(t, paths, FolderRequest{Create: true, Name: name}, "exists")
	}
	for _, create := range []bool{false, true} {
		for folder, why := range map[string]string{"missing": "missing", "file": "not_folder"} {
			browse(t, paths, FolderRequest{Folder: folder, Create: create, Name: "one"}, why)
		}
	}
}

func TestFolderPrivate(t *testing.T) {
	paths := append(browseRoots(t), browseRoots(t)...)
	for _, p := range paths {
		for path, why := range map[string]string{
			p.DataHome + "/noclip/tools": "noclip_home", p.ConfigHome + "/noclip": "noclip_home", p.StateDir + "/secrets": "noclip_home",
			p.DataHome + "/noclip/boxes/b-one/home/src": "box_home", p.StateDir + "/boxes/b-one/run": "box_home",
		} {
			check(t, os.MkdirAll(path, 0700))
			link := paths[0].Home + "/link"
			check(t, os.Symlink(path, link))
			for _, folder := range []string{link, path} {
				browse(t, paths, FolderRequest{Folder: folder, Files: true}, why)
				for _, create := range []bool{false, true} {
					browse(t, paths, FolderRequest{Folder: folder, Create: create, Name: "new"}, why)
				}
			}
			if _, e := os.Stat(path + "/new"); !os.IsNotExist(e) {
				t.Fatal(e)
			}
			check(t, os.Remove(link))
		}
	}
}

// Swap the link while the worker is asking the hub for the inode slot.
func TestFolderPinned(t *testing.T) {
	paths := browseRoots(t)
	home := paths[0].Home
	private := paths[0].StateDir
	check(t, os.Mkdir(home+"/public", 0700))
	check(t, os.Mkdir(private+"/secret", 0700))
	for _, create := range []bool{false, true} {
		for _, reverse := range []bool{false, true} {
			a, b := home, private
			if reverse {
				a, b = b, a
			}
			link := t.TempDir() + "/link"
			check(t, os.Symlink(a, link))
			page, err := (FolderRequest{Folder: link, Files: !create, Create: create, Name: "new"}).run(paths, func(folderID) folderGrant {
				check(t, os.Remove(link))
				check(t, os.Symlink(b, link))
				return folderGrant{OK: true}
			})
			if reverse {
				if f, ok := errors.AsType[*FolderError](err); !ok || f.Why != "noclip_home" {
					t.Fatal(page, err)
				}
			} else {
				check(t, err)
				if !create && (page.Path != home || len(page.Rows) != 1 || page.Rows[0].Name != "public") {
					t.Fatal(page)
				}
			}
		}
	}
	if _, err := os.Stat(private + "/new"); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	_, err := os.Stat(home + "/new")
	check(t, err)
}

// This test binary stands in for a worker that stalls after admission.
// The API tests run the real worker.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == FolderWorkerArg {
		in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
		var job folderJob
		if in.Decode(&job) != nil {
			os.Exit(1)
		}
		fd, err := openPath(unix.AT_FDCWD, job.Request.path(job.Paths[0].Home))
		if err != nil {
			os.Exit(1)
		}
		id, err := identify(fd)
		if err != nil {
			os.Exit(1)
		}
		out.Encode(folderReply{ID: &id})
		var grant folderGrant
		if in.Decode(&grant) != nil {
			os.Exit(1)
		}
		if grant.OK && (job.Request.Folder == "good" || job.Request.Folder == "slow-stat" || job.Request.Bind != nil) {
			if job.Request.Folder == "slow-stat" {
				folder.Metadata = func(int, string) folderRow { time.Sleep(time.Minute); return folderRow{} }
			}
			page, e := job.Request.run(job.Paths, func(folderID) folderGrant { return grant })
			if refused := (*FolderError)(nil); errors.As(e, &refused) {
				out.Encode(folderReply{Refused: refused})
				return
			} else if e != nil {
				os.Exit(1)
			}
			out.Encode(folderReply{Page: page, LookupsSlow: page.Slow})
			if page.Slow {
				time.Sleep(time.Minute)
			}
			return
		}
		if grant.OK {
			time.Sleep(time.Minute)
		}
		out.Encode(folderReply{Refused: &FolderError{Why: "busy"}})
		return
	}
	os.Exit(m.Run())
}

func TestFolderSlots(t *testing.T) {
	f := newFixture(t)
	p := browseRoots(t)[0]
	b := NewFolderBrowser(f.db, p.Home, p.DataHome, p.ConfigHome, p.StateDir)
	check(t, os.Symlink(p.Home, p.Home+"/alias"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, folderWorkers)
	start := func(folder string, n int) {
		go func() { _, err := b.Do(ctx, FolderRequest{Folder: folder}); done <- err }()
		until(t, "admitted", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return len(b.opened) == n })
	}
	busy := func(name string) {
		_, err := b.Do(ctx, FolderRequest{Folder: name})
		if e, ok := errors.AsType[*FolderError](err); !ok || e.Why != "busy" {
			t.Fatal(err)
		}
	}
	start("", 1)
	busy("~")
	busy("alias")
	for i := 2; i <= folderWorkers; i++ {
		start(t.TempDir(), i)
	}
	busy(t.TempDir())
	cancel()
	for range folderWorkers {
		if err := <-done; !errors.Is(err, ErrFolder) {
			t.Fatal(err)
		}
	}
	until(t, "slots released", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return len(b.opened)+len(b.paths) == 0 })
}

// The safety limit counts every entry before filtering. A full directory
// of files must also be bounded, even though none are shown.
func TestFolderCut(t *testing.T) {
	dir := t.TempDir()
	check(t, os.WriteFile(dir+"/file", nil, 0600))
	one, e := os.ReadDir(dir)
	check(t, e)
	for _, extra := range []int{0, 1} {
		var page FolderPage
		page.Fill(-1, slices.Repeat(one, folderEntries+extra), nil, folder.Options{}, nil)
		if page.Cut != (extra == 1) || (page.Total == nil) != page.Cut || len(page.Rows) != 0 || page.Next != "" {
			t.Fatal(page)
		}
	}
}

func TestFolderLongLinkPage(t *testing.T) {
	p := browseRoots(t)
	home := p[0].Home
	target := home + "/" + strings.Repeat("<", 240)
	check(t, os.Mkdir(target, 0700))
	for i := 0; i < 200; i++ {
		check(t, os.Symlink(target, fmt.Sprintf("%s/l%d", home, i)))
	}
	first := browse(t, p, FolderRequest{}, "")
	if first.Next == "" || len(first.Rows) >= 200 || *first.Total != 201 {
		t.Fatal(len(first.Rows), first.Next)
	}
	second := browse(t, p, FolderRequest{After: first.Next}, "")
	if len(first.Rows)+len(second.Rows) != 201 || second.Next != "" {
		t.Fatal(second)
	}
}

// A worker that survives Kill must retain its identity but leave room
// for new reads. Close can return as soon as the survivors have moved.
func TestFolderStuckShutdown(t *testing.T) {
	f := newFixture(t)
	p := browseRoots(t)[0]
	b := NewFolderBrowser(f.db, p.Home, p.DataHome, p.ConfigHome, p.StateDir)
	killed := make(chan *os.Process, folderWorkers)
	moved := make(chan int, folderWorkers)
	b.kill = func(p *os.Process) error { killed <- p; return nil }
	b.move = func(ids []int) error { moved <- ids[0]; return nil }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for i := 0; i < folderWorkers; i++ {
		name := fmt.Sprintf("stuck%d", i)
		check(t, os.Mkdir(p.Home+"/"+name, 0700))
		go b.Do(ctx, FolderRequest{Folder: name})
	}
	until(t, "four reads", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return len(b.opened) == folderWorkers })
	cancel()
	until(t, "freed active slots", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.active == 0 })
	workers := map[int]*os.Process{}
	for range folderWorkers {
		select {
		case proc := <-killed:
			workers[proc.Pid] = proc
			defer proc.Kill()
		case <-time.After(3 * time.Second):
			t.Fatal("missing kill")
		}
	}
	check(t, os.Symlink("stuck0", p.Home+"/alias"))
	for _, path := range []string{"stuck0", "alias"} {
		_, err := b.Do(t.Context(), FolderRequest{Folder: path})
		if e, ok := errors.AsType[*FolderError](err); !ok || e.Why != "busy" {
			t.Fatal(err)
		}
	}
	check(t, os.MkdirAll(p.Home+"/good/one", 0700))
	page, err := b.Do(t.Context(), FolderRequest{Folder: "good"})
	check(t, err)
	if len(page.Rows) != 1 || page.Rows[0].Name != "one" {
		t.Fatal(page)
	}
	closed := make(chan struct{})
	go func() { b.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown waiting for the filesystem")
	}
	for range folderWorkers {
		select {
		case pid := <-moved:
			proc := workers[pid]
			if proc == nil {
				t.Fatal(pid)
			}
			check(t, proc.Kill())
			delete(workers, pid)
		default:
			t.Fatal("shutdown before moving survivors")
		}
	}
	until(t, "workers reaped", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return len(b.opened)+len(b.paths) == 0 })
}

func TestFolderPaths(t *testing.T) {
	paths := browseRoots(t)
	home := paths[0].Home
	check(t, os.Mkdir(home+"/d", 0700))
	check(t, os.Symlink("loop", home+"/loop"))
	for _, name := range []string{"~/d/", "./d", home + "/d/"} {
		if p := browse(t, paths, FolderRequest{Folder: name}, ""); p.From != "" || p.Folder != "~/d" {
			t.Fatal(p)
		}
	}
	for _, name := range []string{"loop", "/proc/self/root", strings.Repeat("x", 256)} {
		browse(t, paths, FolderRequest{Folder: name}, "missing")
	}
	check(t, os.Mkdir(home+"/plain", 0777))
	browse(t, paths, FolderRequest{Create: true, Name: "made"}, "")
	plain, e := os.Stat(home + "/plain")
	check(t, e)
	made, e := os.Stat(home + "/made")
	check(t, e)
	if made.Mode() != plain.Mode() {
		t.Fatal(made.Mode(), plain.Mode())
	}
}

// A previous worker is still in a link lookup in this directory.
func TestFolderStuckLink(t *testing.T) {
	paths := browseRoots(t)
	home := paths[0].Home
	check(t, os.Mkdir(home+"/real", 0700))
	check(t, os.Symlink("real", home+"/link"))
	claim := func(folderID) folderGrant { return folderGrant{OK: true, SkipLookups: true} }
	page, err := (FolderRequest{}).run(paths, claim)
	check(t, err)
	if page.Left != 1 || len(page.Rows) != 1 || page.Rows[0].Name != "real" {
		t.Fatal(page)
	}
	made, err := (FolderRequest{Create: true, Name: "new"}).run(paths, claim)
	check(t, err)
	if made.Folder != "~/new" {
		t.Fatal(made)
	}
}

func TestFolderFiles(t *testing.T) {
	paths := browseRoots(t)
	home := paths[0].Home
	for _, name := range []string{"a10", "a2", ".dot", "bad\xff", "bad\n"} {
		check(t, os.WriteFile(home+"/"+name, []byte("hello"), 0600))
	}
	stamp := time.UnixMilli(1234567)
	check(t, os.Chtimes(home+"/a2", stamp, stamp))
	check(t, os.Mkdir(home+"/z", 0700))
	check(t, unix.Mkfifo(home+"/pipe", 0600))
	check(t, os.WriteFile(paths[0].StateDir+"/secret", nil, 0600))
	for name, target := range map[string]string{"a1": "a2", "y": "z", "dead": "gone", "loop": "loop", "proc": "/proc/self/exe", "special": "pipe", "private": paths[0].StateDir + "/secret"} {
		check(t, os.Symlink(target, home+"/"+name))
	}
	p := browse(t, paths, FolderRequest{Files: true}, "")
	if p.Path != home || p.Left != 6 || p.Hidden != 1 || *p.Total != 7 || len(p.Rows) != 7 {
		t.Fatal(p)
	}
	for i, name := range []string{"y", "z", "a1", "a2", "a10", "dead", "loop"} {
		row := p.Rows[i]
		if row.Name != name || row.File != (i >= 2 && i < 5) || row.Dead != (i >= 5) || row.To != map[string]string{"y": "~/z", "a1": "~/a2"}[name] {
			t.Fatal(row)
		}
		if i == 2 || i == 3 {
			if *row.Size != 5 || *row.Modified != stamp.UnixMilli() {
				t.Fatal(row)
			}
		}
	}
	p = browse(t, paths, FolderRequest{Files: true, Hidden: true}, "")
	if p.Hidden != 0 || *p.Total != 8 || p.Rows[2].Name != ".dot" {
		t.Fatal(p)
	}
}

func TestFolderFilePages(t *testing.T) {
	paths := browseRoots(t)
	home := paths[0].Home
	check(t, os.Mkdir(home+"/z", 0700))
	for i := 1; i <= 400; i++ {
		check(t, os.WriteFile(fmt.Sprintf("%s/a%d", home, i), nil, 0600))
	}
	q := FolderRequest{Files: true}
	for i, want := range []int{200, 200, 1} {
		p := browse(t, paths, q, "")
		if len(p.Rows) != want || *p.Total != 401 || p.Left != 0 || (p.Next == "") != (i == 2) {
			t.Fatal(p)
		}
		for j, r := range p.Rows {
			n := 200*i + j
			if n == 0 && r.Name != "z" || n != 0 && r.Name != fmt.Sprintf("a%d", n) {
				t.Fatal(r)
			}
		}
		q.After = p.Next
	}
	// A file disappearing off page needn't be looked up. A replacement
	// on this page must not be followed, even if its target is regular.
	entries, err := os.ReadDir(home)
	check(t, err)
	check(t, os.Remove(home+"/a400"))
	check(t, os.Remove(home+"/a1"))
	check(t, os.Symlink("a2", home+"/a1"))
	fd, err := openPath(unix.AT_FDCWD, home)
	check(t, err)
	defer unix.Close(fd)
	var page FolderPage
	page.Fill(fd, entries, nil, folder.Options{Files: true}, nil)
	if page.Left != 1 || *page.Total != 400 || page.Rows[1].Name != "a2" {
		t.Fatal(page)
	}
}

func TestFolderStuckFileMetadata(t *testing.T) {
	f := newFixture(t)
	p := browseRoots(t)[0]
	b := NewFolderBrowser(f.db, p.Home, p.DataHome, p.ConfigHome, p.StateDir)
	defer b.Close()
	check(t, os.Mkdir(p.Home+"/slow-stat", 0700))
	for _, name := range []string{"a", "b"} {
		check(t, os.WriteFile(p.Home+"/slow-stat/"+name, nil, 0600))
	}
	q := FolderRequest{Folder: "slow-stat", Files: true}
	page, err := b.Do(t.Context(), q)
	check(t, err)
	if page.Left != 0 || *page.Total != 2 || !slices.Equal(page.Rows, []folderRow{{Name: "a", File: true}, {Name: "b", File: true}}) {
		t.Fatal(page)
	}
	made, err := b.Do(t.Context(), FolderRequest{Folder: q.Folder, Create: true, Name: "new"})
	check(t, err)
	if made.Folder != "~/slow-stat/new" {
		t.Fatal(made)
	}
	picker, err := b.Do(t.Context(), FolderRequest{Folder: q.Folder})
	check(t, err)
	if !slices.Equal(picker.Rows, []folderRow{{Name: "new"}}) {
		t.Fatal(picker)
	}
}
