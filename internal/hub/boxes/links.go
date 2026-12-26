package boxes

// The files that a host agent's text names, for the app to open: the hub reads
// the host's files itself. Every Markdown link to a path is one. A path in code
// marks is one only if the file is there, so that a made-up name or an address
// such as localhost:8080 is never a dead link.

import (
	"context"
	"log"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/filelink"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// How much one text can give, so that its links fit a page with it; and how much
// one reading of a conversation asks of the file system. The team's proposals.
const (
	linksPerText  = 100
	linkBytes     = 8 << 10
	checksPerRead = 500
	checkTime     = 500 * time.Millisecond
	checksAtOnce  = 4
)

// listFiles lists the files that each finished text of a host agent's names.
// The entries are copies.
func (m *Manager) listFiles(k viewKey, entries []conv.Entry) {
	if k.box != launch.HostID {
		return
	}
	var texts []*transcript.Text
	for _, e := range entries {
		for _, event := range e.Events {
			if event.Text != nil && !e.Writing {
				texts = append(texts, event.Text)
			}
		}
	}
	if len(texts) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
	defer cancel()
	var folder, home string
	if err := m.store.DB.QueryRowContext(ctx, `SELECT s.folder,b.home FROM box_drivers d JOIN `+starts+` s USING(box,job)
		JOIN boxes b ON b.id=d.box WHERE d.box=? AND d.agent=?`, k.box, k.agent).Scan(&folder, &home); err != nil {
		log.Printf("box %s: agent %s: the files it names: %v", k.box, k.agent, err)
		return
	}
	m.LinkFiles(ctx, folder, home, texts)
}

// LinkFiles lists the files that each text names, from folder. A text that is
// Filed in a session also gets the pictures that the agent read for it.
func (m *Manager) LinkFiles(ctx context.Context, folder, home string, texts []*transcript.Text) {
	link, done := m.Linker(ctx)
	defer done()
	link(folder, home, texts)
}

// Linker is LinkFiles for texts that come a few at a time and share one limit
// on looking for files, as the rows of a page do. done ends it.
func (m *Manager) Linker(ctx context.Context) (link func(folder, home string, texts []*transcript.Text), done func()) {
	check, done := m.fileCheck(ctx)
	return func(folder, home string, texts []*transcript.Text) {
		linkTexts(ctx, check, folder, home, texts)
	}, done
}

func linkTexts(ctx context.Context, check func(string) atPath, folder, home string, texts []*transcript.Text) {
	var filed []pictureText
	for _, t := range slices.Backward(texts) { // the newest first
		t.Links = linksOf(t.Text, folder, home, func(path string) bool { return check(path).regular })
		var pictures []*transcript.Link
		for i := range t.Links {
			if l := &t.Links[i]; len(pictures) < picturesPerText && pictureName(l.Path) {
				found := check(l.Path)
				l.Width, l.Height, pictures = found.width, found.height, append(pictures, l)
			}
		}
		if len(pictures) > 0 && t.Row > 0 {
			filed = append(filed, pictureText{t, pictures})
		}
	}
	seePictures(ctx, home, filed)
}

func linksOf(text, folder, home string, isFile func(string) bool) (links []transcript.Link) {
	seen, size := map[string]bool{}, 0
	add := func(target, path string, pos filelink.Position) {
		if n := len(target) + len(path); len(links) < linksPerText && size+n <= linkBytes {
			links, size = append(links, transcript.Link{Target: target, Path: path, Position: pos}), size+n
		}
	}
	for _, o := range filelink.Find(text) {
		if path, pos, err := filelink.Resolve(o.Target, folder, home); err == nil && !seen[o.Target] {
			seen[o.Target] = true
			add(o.Target, path, pos)
		}
	}
	for _, code := range filelink.Code(text) {
		if path, pos, ok := codePath(code, folder, home); ok && !seen[code] {
			seen[code] = true
			if isFile(path) {
				add(code, path, pos)
			}
		}
	}
	return links
}

var codeLines = regexp.MustCompile(`:([1-9][0-9]{0,8})(?::([1-9][0-9]{0,8})|-([1-9][0-9]{0,8}))?$`)

// codePath is the file that a code span would name, as written: nothing in it
// is an escape. It may end in :line, :line:column or :line-line.
func codePath(code, folder, home string) (path string, pos filelink.Position, ok bool) {
	if code == "" || len(code) > 500 || code != strings.TrimSpace(code) || strings.ContainsFunc(code, unicode.IsControl) ||
		strings.Contains(code, "://") {
		return "", pos, false
	}
	if at := codeLines.FindStringSubmatchIndex(code); at != nil {
		number := func(i int) int {
			if at[2*i] < 0 {
				return 0
			}
			n, _ := strconv.Atoi(code[at[2*i]:at[2*i+1]])
			return n
		}
		pos = filelink.Position{Line: number(1), Column: number(2), EndLine: number(3)}
		if pos.EndLine > 0 && pos.EndLine < pos.Line {
			return "", pos, false
		}
		code = code[:at[0]]
	}
	switch {
	case strings.HasPrefix(code, "~/"):
		return home + code[1:], pos, home != ""
	case strings.HasPrefix(code, "/"):
		return code, pos, true
	}
	return folder + "/" + code, pos, code != "" && folder != ""
}

// looks are the looks for files under way, by path. Each has one of
// checksAtOnce places until the file system answers, which for a mount that is
// gone can be never. So a path is looked at once at a time, however often it is
// read, and nothing waits for a look that is already late.
type looks struct {
	mu    sync.Mutex
	under map[string]*look
	freed chan struct{}                     // closed, and made anew, as a look ends
	stat  func(string) (os.FileInfo, error) // nil means os.Stat
}

type look struct {
	began time.Time
	done  chan struct{} // closed once found is set
	found atPath
}

// atPath is what a look finds at a path. A picture's size is read from the file.
type atPath struct {
	regular       bool
	width, height int
}

func (l *look) late() bool { return time.Since(l.began) > checkTime }

// at says what is at path, if that is known before ctx ends.
func (l *looks) at(ctx context.Context, path string) (is atPath, known bool) {
	for ctx.Err() == nil {
		l.mu.Lock()
		same := l.under[path]
		if same == nil && len(l.under) < checksAtOnce {
			same = l.start(path)
		}
		var wait chan struct{}
		if same != nil {
			if !same.late() {
				wait = same.done
			}
		} else {
			for _, other := range l.under {
				if !other.late() { // one that may yet make room
					wait = l.freed
				}
			}
		}
		l.mu.Unlock()
		if wait == nil {
			break
		}
		select {
		case <-wait:
			if same != nil {
				return same.found, true
			}
		case <-ctx.Done():
		}
	}
	return atPath{}, false
}

// start begins a look. l.mu is held.
func (l *looks) start(path string) *look {
	if l.under == nil {
		l.under, l.freed = map[string]*look{}, make(chan struct{})
	}
	it := &look{began: time.Now(), done: make(chan struct{})}
	l.under[path] = it
	stat := l.stat
	if stat == nil {
		stat = os.Stat
	}
	go func() {
		info, err := stat(path)
		is := atPath{regular: err == nil && info.Mode().IsRegular()}
		if is.regular && pictureName(path) {
			is.width, is.height = pictureSize(path)
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		it.found = is
		delete(l.under, path)
		close(it.done)
		close(l.freed)
		l.freed = make(chan struct{})
	}()
	return it
}

// fileCheck says what regular file is at a path, for one reading of a
// conversation. An agent's text causes these looks, so they have places of
// their own and none of the file view's, and past their time or number the
// answer is no. Call done after the reading.
func (m *Manager) fileCheck(parent context.Context) (at func(string) atPath, done context.CancelFunc) {
	ctx, done := context.WithCancel(parent)
	var looking context.Context // ctx, with the time that looking may take
	had := map[string]atPath{}
	return func(path string) atPath {
		if is, ok := had[path]; ok || len(had) >= checksPerRead {
			return is
		}
		if looking == nil {
			looking, _ = context.WithTimeout(ctx, checkTime) // done ends it
		}
		is, known := m.looks.at(looking, path)
		if known {
			had[path] = is
		}
		return is
	}, done
}
