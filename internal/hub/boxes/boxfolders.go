package boxes

import (
	"context"
	"errors"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/folder"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

// ListFolder lists a folder of a running box, as the box sees it. What it answers is for show and to
// ask the same box again: the hub opens nothing on Host by it.
func (m *Manager) ListFolder(ctx context.Context, box string, q folder.Query) (folder.Page, error) {
	open := m.opened(box)
	if box == launch.HostID || open == nil { // Host's listings keep folders out: FolderBrowser
		return folder.Page{}, ErrNotOpen
	}
	got, err := folder.List.At(ctx, open.place(), q)
	switch {
	case ctx.Err() == nil && (errors.Is(err, context.Canceled) || errors.Is(err, errStale)):
		return folder.Page{}, ErrNotOpen // the box stopped meanwhile
	case err != nil:
		return folder.Page{}, err
	case !got.Sound(q):
		return folder.Page{}, ops.ErrAnswer
	case got.Why != "":
		return folder.Page{}, &FolderError{Why: got.Why, Folder: got.Page.Folder}
	}
	if got.Page.Rows == nil {
		got.Page.Rows = []folder.Row{}
	}
	return got.Page, nil
}
