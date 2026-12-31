package api

import (
	"cmp"
	"context"
	"github.com/afq984/noclip/internal/transcript/conv"
	"log"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes"
)

// clearedPage is what a page says of a conversation that an agent began with a
// /clear: when, in ms, and the key of the one before it, if the hub can show that.
type clearedPage struct {
	At     int64  `json:"at"`
	Before string `json:"before,omitempty"`
}

// before is the conversation that an agent of the box had before the one with this key,
// or of its subagent the part before the /clear, and when that was.
func (x *connection) before(box, key string) (string, int64) {
	harness, rest, _ := strings.Cut(key, "/")
	session, subagent, _ := strings.Cut(rest, "/")
	if harness != "claude" || x.s.Store == nil {
		return "", 0
	}
	was, at, err := boxes.Before(x.ctx, x.s.Store, box, session)
	if err != nil {
		log.Printf("the conversation before %s: %v", key, err)
	}
	if was == "" {
		return "", 0
	}
	was = harness + "/" + was
	if subagent != "" {
		was += "/" + subagent
	}
	return was, at
}

// readable says whether a conversation of this computer's has a file.
func (x *connection) readable(key string) bool {
	c, up := x.s.transcripts("local")
	if !up {
		return false
	}
	ctx, cancel := context.WithTimeout(x.ctx, 10*time.Second)
	defer cancel()
	opened, err := c.OpenStream(ctx, conv.OpenRequest{Key: key})
	return err == nil && opened.Stream != nil && opened.Stream.Gen != ""
}

// past is what a box's agent, not one of Host's, left behind at a /clear in the conversation with
// this key, or nil if the box has no such conversation of anyone's to read.
func (x *connection) past(box, key string) *boxes.Past {
	session, ok := strings.CutPrefix(key, "claude/")
	if !ok || box == launch.HostID || x.s.Store == nil {
		return nil
	}
	if ok, err := x.hostTables(); err != nil || !ok {
		return nil
	}
	all, err := boxes.Cleared(x.ctx, x.s.Store)
	if err != nil {
		log.Printf("the conversation %s: %v", key, err)
	}
	for _, p := range all {
		if p.Box == box && p.Session == session {
			return &p
		}
	}
	return nil
}

// cleared is nil unless the conversation began with a /clear.
func (x *connection) cleared(box, key string) *clearedPage {
	was, at := x.before(box, key)
	if was == "" {
		return nil
	}
	if ofSubagent(key) {
		if was = x.partBefore(key); was == "" {
			return nil // it began after the /clear
		}
	} else if box == launch.HostID && !x.readable(was) || box != launch.HostID && x.past(box, was) == nil {
		was = ""
	}
	return &clearedPage{at, was}
}

func ofSubagent(key string) bool { return strings.Count(key, "/") == 2 }

// partBefore is what a subagent of the host's wrote last before the /clear that began
// the session in this key, or "" if it wrote nothing.
func (x *connection) partBefore(key string) string {
	for range 8 {
		if key, _ = x.before(launch.HostID, key); key == "" || x.readable(key) {
			return key
		}
	}
	return ""
}

// source is the key of the file that a conversation of this computer's is read from. Of
// a subagent that runs over a /clear it's the part before, until Claude Code writes the
// next step, which goes to the new session's folder.
func (x *connection) source(m, key string) string {
	if m == "local" && ofSubagent(key) && !x.readable(key) {
		return cmp.Or(x.partBefore(key), key)
	}
	return key
}
