package history

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"io"
	"path/filepath"
	"strings"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// File is a session's file that a page is read from, or a subagent's.
type File struct {
	Home     string        // the user's
	Folder   func() string // the one that it started in, or ""
	Subagent bool
	Key      string // the conversation whose file is being read
}

// Mark has the pages marked with what the hub knows. page is asked once for each
// page, and for each text fetched, with the request's context. It returns what
// gives the events of one row as they are to be shown, and what ends the page.
// Call it before the first read.
func (c *Computer) Mark(page func(context.Context, File) (mark func([]transcript.Event) []transcript.Event, done func())) {
	c.Resolver.Decorate = func(ctx context.Context, l conv.Located) (func([]transcript.Event) []transcript.Event, func()) {
		return page(ctx, File{c.Resolver.Home, func() string { return c.startFolder(l.Path) }, l.Subagent, l.Key})
	}
}

// startFolder is the folder that the first row of the file to say one says. A
// file whose first headBytes say none never gets one.
func (c *Computer) startFolder(path string) string {
	c.mu.Lock()
	folder, known := c.folders[path]
	c.mu.Unlock()
	if known {
		return folder
	}
	if folder, known = c.firstFolder(path); !known {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.folders == nil || len(c.folders) >= headsKept {
		c.folders = map[string]string{}
	}
	c.folders[path] = folder
	return folder
}

// firstFolder is startFolder without what it remembers. It isn't known while the file has yet to say it.
func (c *Computer) firstFolder(path string) (folder string, known bool) {
	if session, ok := strings.CutSuffix(filepath.Base(path), ".db"); ok {
		head, err := c.stepsHead(Session{Key: "agy/" + session})
		return head.Cwd, err == nil
	}
	f, err := jsonl.OpenRegular(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	head := &io.LimitedReader{R: f, N: headBytes}
	r := bufio.NewReaderSize(head, 64<<10)
	for folder == "" {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return "", head.N <= 0 // look again next time
		}
		if len(line) <= headRow {
			if v, err := transcript.Decode(bytes.TrimSpace(line)); err == nil {
				folder = cmp.Or(v.Get("cwd").String(), v.Get("payload", "cwd").String())
			}
		}
	}
	return folder, true
}
