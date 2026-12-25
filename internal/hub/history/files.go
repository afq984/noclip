package history

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"io"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// ListFiles has the files that the texts of a page name listed. page is asked
// once for each page, with the request's context. It returns what lists them,
// for the texts of one row, given the folder that the conversation's own file
// started in, or "", and the user's home; and what ends the page. Call it
// before the first read.
func (c *Computer) ListFiles(page func(context.Context) (list func(folder, home string, texts []*transcript.Text), done func())) {
	c.resolver.Decorate = func(ctx context.Context, path string) (func([]transcript.Event), func()) {
		list, done := page(ctx)
		return func(events []transcript.Event) {
			var texts []*transcript.Text
			for _, e := range events {
				if e.Text != nil {
					texts = append(texts, e.Text)
				}
			}
			if len(texts) > 0 {
				list(c.startFolder(path), c.resolver.Home, texts)
			}
		}, done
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
	f, err := jsonl.OpenRegular(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	head := &io.LimitedReader{R: f, N: headBytes}
	r := bufio.NewReaderSize(head, 64<<10)
	for folder == "" {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if head.N > 0 {
				return "" // not there yet: look again next time
			}
			break
		}
		if len(line) <= headRow {
			if v, err := transcript.Decode(bytes.TrimSpace(line)); err == nil {
				folder = cmp.Or(v.Get("cwd").String(), v.Get("payload", "cwd").String())
			}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.folders == nil || len(c.folders) >= headsKept {
		c.folders = map[string]string{}
	}
	c.folders[path] = folder
	return folder
}
