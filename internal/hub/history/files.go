package history

import (
	"bufio"
	"bytes"
	"cmp"
	"io"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// ListFiles has list set the files that the texts of a page name. It is given
// the folder that the conversation's own file started in, or "", and the
// user's home. Call it before the first read.
func (c *Computer) ListFiles(list func(folder, home string, texts []*transcript.Text)) {
	c.resolver.Decorate = func(path string, events []transcript.Event) {
		var texts []*transcript.Text
		for _, e := range events {
			if e.Text != nil {
				texts = append(texts, e.Text)
			}
		}
		if len(texts) > 0 {
			list(c.startFolder(path), c.resolver.Home, texts)
		}
	}
}

// startFolder is the folder that the first row of the file to say one says.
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
	r := bufio.NewReaderSize(io.LimitReader(f, headBytes), 64<<10)
	for folder == "" {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return "" // not there yet: look again next time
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
