package boxes

import (
	"context"
	"io"
	"log"
	"path/filepath"
	"strings"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/filelink"
	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// How many of a text's links are treated as pictures, and in how many texts of
// one reading the Reads are looked for. The team's proposals.
const (
	picturesPerText = 10
	seenPerReading  = 8
)

// placeRows says which session file the places in the entries are of. The
// entries are copies.
func placeRows(session string, entries []conv.Entry) {
	for _, e := range entries {
		for _, event := range e.Events {
			if event.Text != nil {
				event.Text.Session = session
			}
			if r := event.Result; r != nil {
				for i := range r.Images {
					if at := r.Images[i].At; at != nil {
						mine := *at
						mine.Session = session
						r.Images[i].At = &mine
					}
				}
			}
		}
	}
}

// SessionPicture reads a picture from a session of the host agents'.
func (m *Manager) SessionPicture(ctx context.Context, at transcript.ImageAt) (data []byte, media string, err error) {
	var home string
	if err := m.store.DB.QueryRowContext(ctx, `SELECT home FROM boxes WHERE id=?`, launch.HostID).Scan(&home); err != nil {
		return nil, "", err
	}
	return claude.Picture(func(off, n int64) (claude.Range, error) { return fileRange(home, at.Session, off, n) }, at)
}

func pictureName(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

// pictureSize is the pixel size of the picture in a regular file, or zeros.
func pictureSize(path string) (width, height int) {
	f, _, err := filelink.OpenRegular(path)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	head := make([]byte, 256<<10)
	n, _ := io.ReadFull(f, head)
	width, height, _ = blob.Size(head[:n])
	return width, height
}

// seePictures gives the links of t to pictures the ones the agent read.
func seePictures(ctx context.Context, home string, t *transcript.Text, links []*transcript.Link) {
	paths := make([]string, len(links))
	for i, l := range links {
		paths[i] = l.Path
	}
	seen, err := claude.Seen(ctx, func(off, n int64) (claude.Range, error) { return fileRange(home, t.Session, off, n) }, t.Row-1, paths)
	if err != nil {
		log.Printf("the pictures a text names: %v", err)
		return
	}
	for _, l := range links {
		if picture, ok := seen[filepath.Clean(l.Path)]; ok {
			at := *picture.At
			at.Session, picture.At = t.Session, &at
			l.Seen = &picture
		}
	}
}
