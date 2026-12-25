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
	if err := m.store.DB.QueryRowContext(ctx, `SELECT s.folder,b.home FROM box_drivers d JOIN box_starts s USING(box,job)
		JOIN boxes b ON b.id=d.box WHERE d.box=? AND d.agent=?`, k.box, k.agent).Scan(&folder, &home); err != nil {
		log.Printf("box %s: agent %s: the files it names: %v", k.box, k.agent, err)
		return
	}
	check, done := m.fileCheck()
	defer done()
	for _, t := range texts {
		t.Links = linksOf(t.Text, folder, home, check)
	}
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
	began  time.Time
	done   chan struct{} // closed once isFile is set
	isFile bool
}

func (l *look) late() bool { return time.Since(l.began) > checkTime }

// isFile says whether a regular file is at path, if that is known before ctx
// ends.
func (l *looks) isFile(ctx context.Context, path string) (is, known bool) {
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
				return same.isFile, true
			}
		case <-ctx.Done():
		}
	}
	return false, false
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
		l.mu.Lock()
		defer l.mu.Unlock()
		it.isFile = err == nil && info.Mode().IsRegular()
		delete(l.under, path)
		close(it.done)
		close(l.freed)
		l.freed = make(chan struct{})
	}()
	return it
}

// fileCheck says whether a regular file is at a path, for one reading of a
// conversation. An agent's text causes these looks, so they have places of
// their own and none of the file view's, and past their time or number the
// answer is no. Call done after the reading.
func (m *Manager) fileCheck() (isFile func(string) bool, done context.CancelFunc) {
	ctx, done := context.WithTimeout(context.Background(), checkTime)
	found := map[string]bool{}
	return func(path string) bool {
		if is, ok := found[path]; ok || len(found) >= checksPerRead {
			return is
		}
		is, known := m.looks.isFile(ctx, path)
		if known {
			found[path] = is
		}
		return is
	}, done
}
