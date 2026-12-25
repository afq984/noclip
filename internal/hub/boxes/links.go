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
	check := m.fileCheck()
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

// fileCheck says whether a regular file is at a path, for one reading of a
// conversation. An agent's text causes these looks, so they have places of
// their own and none of the file view's, and past their time or number the
// answer is no.
func (m *Manager) fileCheck() func(string) bool {
	found, late := map[string]bool{}, time.After(checkTime)
	return func(path string) bool {
		if is, ok := found[path]; ok || len(found) >= checksPerRead {
			return is
		}
		select {
		case m.checks <- struct{}{}:
		case <-late:
			late = closed
			return false
		}
		answer := make(chan bool, 1)
		go func() {
			defer func() { <-m.checks }() // only once the file system has answered
			info, err := os.Stat(path)
			answer <- err == nil && info.Mode().IsRegular()
		}()
		select {
		case is := <-answer:
			found[path] = is
			return is
		case <-late:
			late = closed
			return false
		}
	}
}

// closed is a time that has passed.
var closed = func() <-chan time.Time {
	c := make(chan time.Time)
	close(c)
	return c
}()
