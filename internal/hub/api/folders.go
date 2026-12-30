package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/boxes/folder"
)

func (x *connection) folderRequest(id, op string, req map[string]json.RawMessage) {
	if box := get[string](req, "box"); box != "host" {
		x.boxFolderRequest(id, op, box, req)
		return
	}
	if x.s.Boxes == nil || x.s.Boxes.Folders == nil {
		x.err(id, "not_supported")
		return
	}
	if !x.limit(true) {
		x.err(id, "rate_limited")
		return
	}
	// Missing or malformed input must never default a creation to Home.
	q := boxes.FolderRequest{Create: op == "folder.create"}
	if !folderAsked(req, &q) || q.Create && !readField(req, "name", &q.Name) {
		x.err(id, "bad_request")
		return
	}
	go func() {
		page, err := x.s.Boxes.Folders.Do(x.ctx, q)
		if err != nil {
			x.reply(id, folderRefused(err), 0)
			return
		}
		if q.Create {
			x.reply(id, map[string]string{"t": "folder.created", "folder": page.Folder}, 0)
			return
		}
		x.reply(id, struct {
			T string `json:"t"`
			boxes.FolderPage
		}{"folder.listed", page}, 0)
	}()
}

func readField(req map[string]json.RawMessage, key string, dst any) bool {
	raw := req[key]
	return len(raw) > 0 && string(raw) != "null" && utf8.Valid(raw) && json.Unmarshal(raw, dst) == nil
}

// folderAsked reads what a folder.list asks for, of Host's folders or a box's.
func folderAsked(req map[string]json.RawMessage, q *boxes.FolderRequest) bool {
	return readField(req, "folder", &q.Folder) && len(q.Folder) < 4096 && !strings.ContainsFunc(q.Folder, unicode.IsControl) &&
		(req["after"] == nil || readField(req, "after", &q.After)) &&
		(req["files"] == nil || readField(req, "files", &q.Files)) && (req["hidden"] == nil || readField(req, "hidden", &q.Hidden))
}

// boxFolderRequest lists a folder of a box, which the box itself does. Making one isn't offered there.
func (x *connection) boxFolderRequest(id, op, box string, req map[string]json.RawMessage) {
	if op != "folder.list" || x.s.Boxes == nil || x.s.Boxes.ListFolder == nil {
		x.err(id, "not_supported")
		return
	}
	b, listed := x.s.State.ListedBox(box)
	if !listed || !launch.ValidID(box) {
		x.reply(id, boxError("not_found", "not_found", nil), 0)
		return
	}
	if !x.limit(true) {
		x.err(id, "rate_limited")
		return
	}
	var q boxes.FolderRequest
	if !folderAsked(req, &q) {
		x.err(id, "bad_request")
		return
	}
	unavailable := func(reason string) {
		x.reply(id, boxError("box_unavailable", "box_unavailable", map[string]string{"reason": reason}), 0)
	}
	if x.s.Boxes.Off != "" {
		unavailable("failed")
		return
	}
	if state := boxState(b); state != "running" { // a listing never starts a box
		unavailable(state)
		return
	}
	go func() {
		page, err := x.s.Boxes.ListFolder(x.ctx, box, folder.Query{Folder: q.Folder, After: q.After, Files: q.Files, Hidden: q.Hidden})
		// A crash may break the stream before the router returns ErrNotOpen.
		if err != nil {
			if now, ok := x.s.State.ListedBox(box); ok && boxState(now) != "running" {
				unavailable(boxState(now))
				return
			}
		}
		switch refused, isFolder := errors.AsType[*boxes.FolderError](err); {
		case err == nil:
			x.reply(id, struct {
				T string `json:"t"`
				folder.Page
			}{"folder.listed", page}, 0)
		case isFolder:
			x.reply(id, folderRefused(refused), 0)
		case errors.Is(err, boxes.ErrNotOpen):
			unavailable("recovering")
		case errors.Is(err, client.ErrNoAttach): // a box from an older hub
			unavailable("restart")
		default:
			why := "failed"
			if errors.Is(err, context.DeadlineExceeded) {
				why = "slow"
			} else {
				log.Printf("box %s: a folder can't be listed: %v", box, err)
			}
			x.reply(id, folderRefused(&boxes.FolderError{Folder: q.Folder, Why: why}), 0)
		}
	}()
}
