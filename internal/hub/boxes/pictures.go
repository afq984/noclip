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
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// How many of a text's links are treated as pictures. The team's proposal.
const picturesPerText = 10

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
	return claude.Picture(ctx, func(off, n int64) (adapter.Range, error) {
		return claude.ReadRange(ctx, ops.Host(home), at.Session, off, n)
	}, at)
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

// pictureText is a filed text with links to pictures.
type pictureText struct {
	text  *transcript.Text
	links []*transcript.Link
}

// seePictures gives the links of texts to pictures the ones the agent read. The
// texts are of one session.
func seePictures(ctx context.Context, home string, texts []pictureText) {
	if len(texts) == 0 {
		return
	}
	shown := make([]claude.Shown, len(texts))
	for i, t := range texts {
		shown[i].Row = t.text.Row - 1
		for _, l := range t.links {
			shown[i].Paths = append(shown[i].Paths, l.Path)
		}
	}
	session := texts[0].text.Session
	seen, err := claude.Seen(ctx, func(off, n int64) (adapter.Range, error) {
		return claude.ReadRange(ctx, ops.Host(home), session, off, n)
	}, shown)
	if err != nil {
		log.Printf("the pictures that texts name: %v", err)
		return
	}
	for i, t := range texts {
		for _, l := range t.links {
			if picture, ok := seen[i][l.Path]; ok {
				at := *picture.At
				at.Session, picture.At = session, &at
				l.Seen = &picture
			}
		}
	}
}
