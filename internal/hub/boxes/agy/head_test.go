package agy_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/agy/agytest"
)

const headID = "10000000-0000-4000-8000-000000000009"

func TestHead(t *testing.T) {
	notes := func(text string) string {
		if strings.HasPrefix(text, "note:") {
			return ""
		}
		return text
	}
	old := string(agytest.Field(1, string(agytest.Field(1, "file:///home/u/my%20work/"))))
	for _, tc := range []struct {
		name         string
		make         func(c *agytest.Conversation)
		title, where string
	}{
		{"the first that isn't a program's", func(c *agytest.Conversation) {
			c.Step(23, 3, agytest.Field(30, "x"))
			c.Asks("note: be good")
			c.Asks(" Fix the page\n")
			c.Asks("And the other")
		}, "Fix the page", "/home/u/web"},
		{"asked late", func(c *agytest.Conversation) {
			for range 30 {
				c.Says("I start.", true)
			}
			c.Asks("Go on.")
		}, "Go on.", "/home/u/web"},
		{"a subagent's", func(c *agytest.Conversation) { c.Told("Look at it."); c.Says("I start.", true) }, "", ""},
		{"none yet", func(c *agytest.Conversation) {}, "", ""},
		{"the folder in the other place", func(c *agytest.Conversation) {
			c.Asks("Go.")
			c.Run("UPDATE trajectory_metadata_blob SET data=?", old)
		}, "Go.", "/home/u/my work"},
		{"no folder of this computer's", func(c *agytest.Conversation) {
			c.Asks("Go.")
			c.Run("UPDATE trajectory_metadata_blob SET data=?", agytest.Field(7, "ssh://there/home/u"))
		}, "Go.", ""},
		{"no folder", func(c *agytest.Conversation) { c.Asks("Go."); c.Run("DELETE FROM trajectory_metadata_blob") }, "Go.", ""},
		{"no table of folders", func(c *agytest.Conversation) { c.Asks("Go."); c.Run("DROP TABLE trajectory_metadata_blob") }, "Go.", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := agy.Stored{Home: t.TempDir(), Session: headID, Others: true, Running: true}
			c := agytest.New(t, s.Home, headID, "/home/u/web")
			tc.make(c)
			for _, open := range []bool{true, false} {
				f, err := s.File()
				if err != nil || f.InUse != open || f.Size == 0 || f.At.IsZero() {
					t.Errorf("%+v (%v)", f, err)
				}
				if title, where, err := s.Head(t.Context(), notes); err != nil || title != tc.title || where != tc.where {
					t.Errorf("open %v: %q in %q (%v)", open, title, where, err)
				}
				if files, _ := os.ReadDir(filepath.Join(s.Home, agy.Folder)); !open && len(files) != 1 {
					t.Error("reading one that has just ended leaves files:", files)
				}
				c.Close()
			}
		})
	}
	if _, err := (agy.Stored{Home: t.TempDir(), Session: headID}).File(); !errors.Is(err, os.ErrNotExist) {
		t.Error("one that isn't there:", err)
	}
	if _, err := (agy.Stored{Home: t.TempDir(), Session: "../x"}).File(); !errors.Is(err, agy.ErrInput) {
		t.Error("one that is no name:", err)
	}
}
