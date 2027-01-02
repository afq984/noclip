package history

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/agy/agytest"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

func agyID(n int) string { return fmt.Sprintf("%08d-2222-4222-8222-222222222222", n) }

func TestStepsAreListed(t *testing.T) {
	home := t.TempDir()
	c := New(home)
	listed := func() map[string]string {
		t.Helper()
		got := map[string]string{}
		for _, s := range c.Sessions() {
			if h, ok := c.Head(s); ok && s.Kind == "agy" {
				got[s.Key] = h.Title + "|" + h.Cwd
			}
		}
		return got
	}
	open := agytest.New(t, home, agyID(1), "/home/u/web")
	if got := listed(); len(got) != 0 {
		t.Error("lists one that nothing was asked in:", got)
	}
	open.Asks("[noclip] Not from the user. An agent has a message for you.")
	open.Asks("Fix the login page\nand the other")
	closed := agytest.New(t, home, agyID(2), "")
	closed.Asks("Go.")
	closed.Close()
	subagent := agytest.New(t, home, agyID(3), "/home/u/web")
	subagent.Told("Look at every page.")
	subagent.Says("I start.", true)
	folder := filepath.Join(home, agy.Folder)
	for name, err := range map[string]error{
		"a folder": os.Mkdir(filepath.Join(folder, agyID(4)+".db"), 0o700),
		"a link":   os.Symlink(filepath.Join(folder, agyID(2)+".db"), filepath.Join(folder, agyID(5)+".db")),
		"no ID":    os.Link(filepath.Join(folder, agyID(2)+".db"), filepath.Join(folder, "copy.db")),
		"no file":  os.WriteFile(filepath.Join(folder, agyID(6)+".db"), []byte("something else"), 0o600),
	} {
		if err != nil {
			t.Fatal(name, err)
		}
	}
	got := listed()
	if len(got) != 2 || got["agy/"+agyID(1)] != "Fix the login page|/home/u/web" || got["agy/"+agyID(2)] != "Go.|" {
		t.Error(got)
	}
	// What an open one was told last isn't in its file yet.
	at := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(folder, agyID(1)+".db-wal"), at, at); err != nil {
		t.Fatal(err)
	}
	if first := c.Sessions()[0]; first.Key != "agy/"+agyID(1) || first.At != at.UnixMilli() {
		t.Errorf("%+v", first)
	}
}

// said is what a page has of the entries: a sign for each event, and its text.
func saidIn(entries []conv.Entry) string {
	var out []string
	for _, e := range entries {
		for _, event := range e.Events {
			switch {
			case event.User != nil:
				out = append(out, fmt.Sprint("> ", event.User.Text, map[bool]string{true: " (whose?)"}[event.User.From != nil]))
			case event.Text != nil:
				out = append(out, event.Text.Text)
			case event.Notice != nil:
				out = append(out, "! "+event.Notice.Text)
			}
		}
		if e.Writing {
			out = append(out, "…")
		}
	}
	return strings.Join(out, "\n")
}

func TestSteps(t *testing.T) {
	home := t.TempDir()
	c := New(home)
	var marked []string
	c.Mark(func(ctx context.Context, f File) (func([]transcript.Event) []transcript.Event, func()) {
		return func(events []transcript.Event) []transcript.Event {
			marked = append(marked, f.Key+" "+f.Folder())
			return events
		}, func() { marked = append(marked, "done") }
	})
	file := agytest.New(t, home, agyID(1), "/home/u/web")
	for n := range 100 {
		file.Asks(fmt.Sprint("Question ", n))
		file.Says(fmt.Sprint("Answer ", n), true)
	}
	s, err := c.Converse("agy/" + agyID(1))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	next := func() conv.Update {
		t.Helper()
		select {
		case <-s.News():
			return s.Next()
		case <-time.After(20 * time.Second):
			t.Fatal("no news")
			return conv.Update{}
		}
	}
	u := next()
	if said := saidIn(u.Entries); !u.Whole || u.FromStart || u.State != conv.Shown || !strings.HasSuffix(said, "> Question 99\nAnswer 99") || strings.Contains(said, "Question 0\n") {
		t.Fatalf("%+v: %s", u.State, said)
	}
	if want := "agy/" + agyID(1) + " /home/u/web"; marked[0] != want || !slices.Contains(marked, "done") {
		t.Errorf("marked %q", marked[:1])
	}
	marked = nil
	older, top, err := s.Before(t.Context(), u.Entries[0].ID)
	if err != nil || top || len(older) == 0 || older[len(older)-1].ID >= u.Entries[0].ID || len(marked) != len(older)+1 {
		t.Errorf("%d before, from the start: %v, marked %d (%v)", len(older), top, len(marked), err)
	}
	for !top && err == nil {
		older, top, err = s.Before(t.Context(), older[0].ID)
	}
	if err != nil || !strings.HasPrefix(saidIn(older), "> Question 0\nAnswer 0\n") {
		t.Errorf("the start: %v", err)
	}
	marked = nil
	if e, err := s.Entry(t.Context(), older[0].ID); err != nil || saidIn([]conv.Entry{e}) != "> Question 0" || len(marked) != 2 {
		t.Errorf("one entry, marked %d (%v)", len(marked), err)
	}
	if _, err := s.Entry(t.Context(), 7); !errors.Is(err, adapter.ErrReplaced) {
		t.Error("one that isn't there:", err)
	}

	// It goes on in its terminal, which then ends in the middle of an answer.
	grows := func(want string) {
		t.Helper()
		for start := time.Now(); ; {
			if u := next(); !u.Whole && len(u.Entries) > 0 {
				if got := saidIn(u.Entries); got != want {
					t.Fatalf("%q, want %q", got, want)
				}
				return
			}
			if time.Since(start) > 20*time.Second {
				t.Fatal("nothing new")
			}
		}
	}
	file.Says("One more", false)
	grows("One more\n…")
	file.Close()
	grows("One more\n! Reply cut short.")
	// A look too soon after the last one reads nothing, and is made up for.
	for n := 0; s.due.Load() == 0; n++ {
		if s.Next(); n > 100 {
			t.Fatal("no look is too soon")
		}
	}
	next()
	if files, err := os.ReadDir(filepath.Join(home, agy.Folder)); err != nil || len(files) != 1 {
		t.Errorf("reading leaves files: %v (%v)", files, err)
	}
	s.Close()
	s.Close()
}

// The user scrolls up, or opens a long text, before the next look tells that the terminal ended.
func TestStepsJustEnded(t *testing.T) {
	for what, ask := range map[string]func(s *Steps, id int64) error{
		"before": func(s *Steps, id int64) error { _, _, err := s.Before(t.Context(), id); return err },
		"entry":  func(s *Steps, id int64) error { _, err := s.Entry(t.Context(), id); return err },
	} {
		t.Run(what, func(t *testing.T) {
			home := t.TempDir()
			file := agytest.New(t, home, agyID(1), "")
			for range 100 {
				file.Asks("Go on.")
			}
			file.Says("Half", false)
			s, err := New(home).Converse("agy/" + agyID(1))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			<-s.News()
			first := s.Next().Entries[0].ID
			file.Close()
			if err := ask(s, first); err != nil {
				t.Fatal(err)
			}
			if files, err := os.ReadDir(filepath.Join(home, agy.Folder)); err != nil || len(files) != 1 {
				t.Errorf("reading leaves files: %v (%v)", files, err)
			}
			for said := ""; said != "Half\n! Reply cut short."; {
				select {
				case <-s.News():
					said = saidIn(s.Next().Entries)
				case <-time.After(20 * time.Second):
					t.Fatal("the last answer goes on")
				}
			}
		})
	}
}

func TestStepsThatCannotBeRead(t *testing.T) {
	home := t.TempDir()
	c := New(home)
	agytest.New(t, home, agyID(1), "").Close()
	folder := filepath.Join(home, agy.Folder)
	if err := os.Rename(filepath.Join(folder, agyID(1)+".db"), filepath.Join(home, "x.db")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "x.db"), filepath.Join(folder, agyID(1)+".db")); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"agy/" + agyID(1), "agy/" + agyID(2), "agy/../../x", "claude/" + agyID(1), "agy/"} {
		if s, err := c.Converse(key); err == nil {
			s.Close()
			t.Error("opens", key)
		}
	}
	if err := os.WriteFile(filepath.Join(folder, agyID(3)+".db"), []byte("something else"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := c.Converse("agy/" + agyID(3))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	<-s.News()
	if u := s.Next(); u.State != conv.Unread {
		t.Errorf("%+v", u)
	}

	agytest.New(t, home, agyID(4), "").Close()
	gone, err := c.Converse("agy/" + agyID(4))
	if err != nil {
		t.Fatal(err)
	}
	defer gone.Close()
	path := filepath.Join(folder, agyID(4)+".db")
	if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil {
		t.Fatal(err)
	}
	if u := gone.Next(); u.State != conv.Unread {
		t.Errorf("%+v", u)
	}
}
