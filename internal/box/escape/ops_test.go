package escape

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

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/hub/boxes/folder"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/transcript/conv"
	"golang.org/x/sys/unix"
)

// The box's home has the same path as the host's, and both have files of the same names. What the
// hub asks of a box is read there, and the host's files stay unread.
func TestOpsInBox(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	program, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("NOCLIP_OPS_BIN")))
	if err != nil {
		t.Fatal(err)
	}
	inside, work := h.data+"/boxes/"+boxID+"/home", h.home+"/work/src"
	b := h.startReal(t, boxID, nil).client(t, "")
	write(t, h.programs+"/noclip-ops", string(program), 0700) // while the box runs, as a new hub does
	box := ops.Box(h.home, func(ctx context.Context, request []byte, most int32) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return b.Attach(ctx, client.Command{Args: []string{launch.ProgramsDir + "/noclip-ops"}, Dir: "/", Env: []string{}}, request, most)
	})
	// Each place has its own answer to everything that is asked.
	const thread, line = "10000000-0000-4000-8000-000000000001", "30000000-0000-4000-8000-000000000001"
	const other = "20000000-0000-4000-8000-000000000002" // which only the host has
	rollout := func(thread string) string {
		return "/.codex/sessions/2026/12/26/rollout-2026-12-26T00-00-00-" + thread + ".jsonl"
	}
	text := func(home string) string {
		var rows strings.Builder
		for i := range 100 {
			fmt.Fprintf(&rows, `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"%s %02d"}]}}`+"\n", home, i)
		}
		rows.WriteString(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"one"}}` + "\n")
		return rows.String()
	}
	taken := `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"one","item":{"type":"UserMessage","client_id":"` + line + `"}}}` + "\n"
	write(t, h.home+"/.codex/config.toml", `model_provider = "own"`, 0600)
	write(t, h.home+"/work/src/.git/HEAD", "", 0600)
	write(t, h.home+rollout(thread), text("host"), 0600)
	write(t, h.home+rollout(other), text("host"), 0600)
	write(t, inside+"/.codex/config.toml", "", 0600)
	write(t, inside+"/work/.git/HEAD", "", 0600)
	write(t, inside+rollout(thread), text("box")+taken, 0600)
	if err := os.MkdirAll(inside+"/work/src", 0700); err != nil {
		t.Fatal(err)
	}
	steer, err := codex.SteerLine(line, thread, "one", "And this.", nil)
	if err != nil {
		t.Fatal(err)
	}
	read := watchReads(t, h.home, h.data)
	says := func(entries []conv.Entry, err error) (string, error) {
		if err != nil || len(entries) == 0 {
			return "nothing", err
		}
		return entries[0].Events[0].Text.Text, nil
	}
	view := func(p ops.Place) (v *codex.View, gen string, first int64, err error) {
		v = codex.NewView(p, thread)
		_, _, err = v.Refresh(t.Context(), codex.Said{})
		u, _ := v.Since(0)
		if err == nil && len(u.Entries) == 0 {
			err = errors.New("nothing on the page")
		}
		if err != nil {
			return nil, "", 0, err
		}
		return v, u.Gen, u.Entries[0].ID, nil
	}
	reads := map[string]func(ops.Place) (string, error){
		"the project to trust": func(p ops.Place) (string, error) { return codex.Project.At(t.Context(), p, work) },
		"whether it's logged out": func(p ops.Place) (string, error) {
			out, err := codex.LoggedOut.At(t.Context(), p, struct{}{})
			return fmt.Sprint(out), err
		},
		"the end of the conversation": func(p ops.Place) (string, error) { return says(codex.Recent(t.Context(), p, thread)) },
		"what comes before the page": func(p ops.Place) (string, error) {
			v, gen, first, err := view(p)
			if err != nil {
				return "", err
			}
			older, _, err := v.Older(t.Context(), gen, first)
			return says(older, err)
		},
		"a row before the page": func(p ops.Place) (string, error) {
			v, gen, first, err := view(p)
			if err != nil {
				return "", err
			}
			older, _, err := v.Older(t.Context(), gen, first)
			if err != nil {
				return "", err
			}
			e, err := v.OlderEntry(t.Context(), gen, older[1].ID)
			return says([]conv.Entry{e}, err)
		},
		"whether a message was taken": func(p ops.Place) (string, error) {
			taken, err := codex.Took.At(t.Context(), p, steer.Bytes)
			return fmt.Sprint(taken), err
		},
		"whether there's a conversation": func(p ops.Place) (string, error) {
			filed, err := codex.Filed.At(t.Context(), p, other)
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
			return fmt.Sprint(filed), err
		},
	}
	want := map[string][2]string{ // in the box, on the host
		"the project to trust":           {h.home + "/work", h.home + "/work/src"},
		"whether it's logged out":        {"true", "false"},
		"the end of the conversation":    {"box 36", "host 36"},
		"what comes before the page":     {"box 00", "host 00"},
		"a row before the page":          {"box 01", "host 01"},
		"whether a message was taken":    {"true", "false"},
		"whether there's a conversation": {"false", "true"},
	}
	for name, ask := range reads {
		if got, err := ask(box); err != nil || got != want[name][0] {
			t.Errorf("%s, in the box: %q, %v", name, got, err)
		}
		if got := read(); len(got) != 0 {
			t.Errorf("%s, of the box: the host's %q were read", name, got)
		}
		if got, err := ask(ops.Host(h.home)); err != nil || got != want[name][1] {
			t.Errorf("%s, on the host: %q, %v", name, got, err)
		}
		if got := read(); len(got) == 0 { // so that a read would have been seen
			t.Errorf("%s, of the host: no file was read", name)
		}
	}
}

// A session's file is read in the box, also where Host has one of the same session, and also through
// a link that names one of Host's. Nothing else than a session's file can be asked for.
func TestClaudeRangeInBox(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	program, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("NOCLIP_OPS_BIN")))
	if err != nil {
		t.Fatal(err)
	}
	inside := h.data + "/boxes/" + boxID + "/home"
	b := h.startReal(t, boxID, nil).client(t, "")
	write(t, h.programs+"/noclip-ops", string(program), 0700)
	box := ops.Box(h.home, func(ctx context.Context, request []byte, most int32) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return b.Attach(ctx, client.Command{Args: []string{launch.ProgramsDir + "/noclip-ops"}, Dir: "/", Env: []string{}}, request, most)
	})
	const both, hosts = "10000000-0000-4000-8000-000000000001", "20000000-0000-4000-8000-000000000002"
	const linked, within = "30000000-0000-4000-8000-000000000003", "40000000-0000-4000-8000-000000000004"
	const projects = "/.claude/projects/"
	write(t, h.home+projects+"-w/"+both+".jsonl", "host's", 0600)
	write(t, h.home+projects+"-w/"+hosts+".jsonl", "host's", 0600)
	write(t, h.home+"/secret/key.jsonl", "host's", 0600)
	write(t, inside+projects+"-w/"+both+".jsonl", "box's", 0600)
	write(t, inside+"/elsewhere/"+within+".jsonl", "box's too", 0600)
	link := func(to, at string) {
		t.Helper()
		if err := os.Symlink(to, inside+projects+at); err != nil {
			t.Fatal(err)
		}
	}
	link("../../../secret/key.jsonl", "-w/"+linked+".jsonl")
	link(h.home+"/elsewhere", "-linked")
	read := watchReads(t, h.home, h.data)
	ask := func(session string, off, n int64) (string, error) {
		t.Helper()
		r, err := claude.ReadRange(t.Context(), box, session, off, n)
		if seen := read(); len(seen) != 0 {
			t.Errorf("%q: the host's %q were read", session, seen)
		}
		return string(r.Data), err
	}
	for session, want := range map[string]string{both: "box's", within: "box's too", hosts: ""} {
		if got, err := ask(session, 0, 100); got != want || err != nil {
			t.Errorf("%s: %q, %v, want %q", session, got, err, want)
		}
	}
	if got, err := ask(both, 2, 2); got != "x'" || err != nil {
		t.Errorf("a part: %q, %v", got, err)
	}
	if got, err := ask(linked, 0, 100); got != "" || err == nil { // it names nothing there
		t.Errorf("a link to the host's: %q, %v", got, err)
	}
	for _, session := range []string{"../" + both, "../../../secret/key", h.home + "/secret/key", "", "*"} {
		if got, err := ask(session, 0, 100); got != "" || !errors.Is(err, claude.ErrStart) {
			t.Errorf("%q: %q, %v", session, got, err)
		}
	}
	for _, q := range [][2]int64{{-1, 1}, {0, 0}, {0, -1}, {0, claude.RangeBound + 1}} {
		if got, err := ask(both, q[0], q[1]); got != "" || !errors.Is(err, claude.ErrStart) {
			t.Errorf("%v: %q, %v", q, got, err)
		}
	}
	link("gone", "-nowhere") // with that, one that isn't found may be there
	if got, err := ask(hosts, 0, 100); got != "" || err == nil || errors.Is(err, os.ErrNotExist) {
		t.Errorf("a folder that can't be looked at: %q, %v", got, err)
	}
	if r, err := claude.ReadRange(t.Context(), ops.Host(h.home), hosts, 0, 100); err != nil || string(r.Data) != "host's" || len(read()) == 0 {
		t.Errorf("on the host: %q, %v", r.Data, err) // or its reads weren't seen
	}
}

// A box's listing is of the box's own files, also where Host has a folder of the same name, and also
// through a link that names one of Host's.
func TestFolderInBox(t *testing.T) {
	requireBwrap(t)
	h := newHost(t)
	program, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), os.Getenv("NOCLIP_OPS_BIN")))
	if err != nil {
		t.Fatal(err)
	}
	inside := h.data + "/boxes/" + boxID + "/home"
	b := h.startReal(t, boxID, nil).client(t, "")
	write(t, h.programs+"/noclip-ops", string(program), 0700)
	box := ops.Box(h.home, func(ctx context.Context, request []byte, most int32) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return b.Attach(ctx, client.Command{Args: []string{launch.ProgramsDir + "/noclip-ops"}, Dir: "/", Env: []string{}}, request, most)
	})
	write(t, h.home+"/work/hosts-file", "", 0600)
	write(t, h.home+"/secret/key", "", 0600)
	write(t, inside+"/work/boxes-file", "", 0600)
	for name, to := range map[string]string{"work/out": h.home + "/secret", "work/data": h.data} {
		if err := os.Symlink(to, inside+"/"+name); err != nil {
			t.Fatal(err)
		}
	}
	read := watchReads(t, h.home, h.data)
	ask := func(path string) folder.Listed {
		t.Helper()
		q := folder.Query{Folder: path, Files: true}
		got, err := folder.List.At(t.Context(), box, q)
		if err != nil || !got.Sound(q) {
			t.Fatalf("%s: %+v, %v", path, got, err)
		}
		if seen := read(); len(seen) != 0 {
			t.Fatalf("%s: the host's %q were read", path, seen)
		}
		return got
	}
	got := ask("work")
	names := []string{}
	for _, r := range got.Page.Rows {
		names = append(names, r.Name)
	}
	// What the links name isn't in the box, so they lead nowhere there.
	if !slices.Equal(names, []string{"boxes-file", "data", "out"}) || !got.Page.Rows[1].Dead || !got.Page.Rows[2].Dead {
		t.Fatalf("%+v", got.Page)
	}
	for _, path := range []string{"work/out", h.home + "/secret", h.data + "/boxes"} {
		if got := ask(path); got.Why != "missing" || len(got.Page.Rows) != 0 {
			t.Fatalf("%s: %+v", path, got)
		}
	}
}

// watchReads returns a function that says what was opened since the last time, of all in dir now
// that isn't in but.
func watchReads(t *testing.T, dir, but string) func() []string {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	watched := map[int32]string{}
	if err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		if p == but {
			return filepath.SkipDir
		}
		w, err := unix.InotifyAddWatch(fd, p, unix.IN_OPEN|unix.IN_ACCESS)
		watched[int32(w)] = strings.TrimPrefix(p, dir)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read := func() (names []string) {
		buf := make([]byte, 64<<10)
		for {
			n, err := unix.Read(fd, buf)
			if err != nil || n <= 0 {
				return slices.Compact(names)
			}
			for at := 0; at < n; {
				w := int32(uint32(buf[at]) | uint32(buf[at+1])<<8 | uint32(buf[at+2])<<16 | uint32(buf[at+3])<<24)
				size := int(buf[at+12]) | int(buf[at+13])<<8
				names = append(names, watched[w]+"/"+strings.TrimRight(string(buf[at+16:at+16+size]), "\x00"))
				at += 16 + size
			}
		}
	}
	read() // the walk itself
	return read
}
