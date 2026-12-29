package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes"
)

// bindMounts answers box.bindMounts.add and .remove.
func (x *connection) bindMounts(id string, add bool, req map[string]json.RawMessage) {
	if x.s.Boxes.Bind == nil {
		x.err(id, "not_supported")
		return
	}
	// A field of the wrong kind must not pass for one left out: that would make
	// a check of an add, or read-only of read-write.
	var box, path string
	var write bool
	read := func(key string, dst any) bool {
		raw := req[key]
		return raw == nil || string(raw) != "null" && utf8.Valid(raw) && json.Unmarshal(raw, dst) == nil
	}
	if !read("box", &box) || !read("write", &write) || !read("path", &path) || path == "" ||
		len(path) >= 4096 || strings.ContainsFunc(path, unicode.IsControl) || !add && box == "" {
		x.err(id, "bad_request")
		return
	}
	if box != "" {
		if b, ok := x.s.State.ListedBox(box); !ok || box == launch.HostID || b.Reason == "closed" {
			x.err(id, "not_found")
			return
		}
	}
	if !x.limit(true) {
		x.err(id, "rate_limited")
		return
	}
	go func() { // a change goes on when this connection drops
		var got boxes.BindFolder
		var err error
		if add {
			got, err = x.s.Boxes.Bind(context.Background(), box, path, write)
		} else {
			err = x.s.Boxes.Unbind(context.Background(), box, path)
		}
		switch refused := (*boxes.FolderError)(nil); {
		case errors.As(err, &refused):
			x.reply(id, folderRefused(err), 0)
		case errors.Is(err, sql.ErrNoRows):
			x.err(id, "not_found")
		case err != nil:
			log.Printf("box %s: bind mounts: %v", box, err)
			msg := "box_unavailable"
			if why, ok := errors.AsType[NotSetUp](err); ok {
				msg = why.Error()
			}
			x.reply(id, boxError("box_unavailable", msg, map[string]string{"reason": "failed"}), 0)
		case add:
			ok := map[string]any{"t": "ok", "path": got.Folder}
			if len(got.Keys) > 0 {
				ok["keys"] = got.Keys
			}
			x.reply(id, ok, 0)
		default:
			x.reply(id, map[string]any{"t": "ok"}, 0)
		}
	}()
}
