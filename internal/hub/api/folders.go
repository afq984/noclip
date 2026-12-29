package api

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub/boxes"
)

func (x *connection) folderRequest(id, op string, req map[string]json.RawMessage) {
	if get[string](req, "box") != "host" || x.s.Boxes == nil || x.s.Boxes.Folders == nil {
		x.err(id, "not_supported")
		return
	}
	if !x.limit(true) {
		x.err(id, "rate_limited")
		return
	}
	// Missing or malformed input must never default a creation to Home.
	q := boxes.FolderRequest{Create: op == "folder.create"}
	read := func(key string, dst any) bool {
		raw := req[key]
		return len(raw) > 0 && string(raw) != "null" && utf8.Valid(raw) && json.Unmarshal(raw, dst) == nil
	}
	if !read("folder", &q.Folder) || len(q.Folder) >= 4096 || strings.ContainsFunc(q.Folder, unicode.IsControl) ||
		q.Create && !read("name", &q.Name) || req["after"] != nil && !read("after", &q.After) ||
		req["files"] != nil && !read("files", &q.Files) || req["hidden"] != nil && !read("hidden", &q.Hidden) {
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
