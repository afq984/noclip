package boxes

import (
	"context"
	"net"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/box/wire"
)

func filePeer(t *testing.T, ctx context.Context, m *Manager, b box, l *net.UnixListener, path string) (*fileSession, net.Conn) {
	t.Helper()
	result := make(chan *fileSession, 1)
	go func() { session, _ := m.filesFrom(ctx, b.ID, FileRequest{Path: path}); result <- session }()
	until := time.Now().Add(3 * time.Second)
	check(t, l.SetDeadline(until))
	peer, err := l.Accept()
	check(t, err)
	t.Cleanup(func() { peer.Close() })
	check(t, peer.SetDeadline(until))
	h := wire.Hello{Version: 1, Instance: b.Instance}
	check(t, wire.Write(peer, h))
	var got wire.Hello
	check(t, wire.Read(peer, &got))
	s := <-result
	if s == nil || !reflect.DeepEqual(got, h) || s.instance != b.Instance {
		t.Fatal(s, got)
	}
	t.Cleanup(s.close)
	return s, peer
}

func TestFileSlotsAndShutdown(t *testing.T) {
	m, f := manager(t)
	a, l := f.peer(t, m)
	b, other := f.peer(t, m)
	r := getRouter(t, m, a)
	for _, id := range []string{"", "../", launch.HostID, "unlisted", a.ID, b.ID} {
		if s, code := m.filesFrom(t.Context(), id, FileRequest{Path: "/x"}); s != nil || code != "box_offline" {
			t.Fatal(id, s, code)
		}
	}
	admit(r)
	admit(getRouter(t, m, b))
	hang := func(ctx context.Context, path string) <-chan string {
		s, p := filePeer(t, ctx, m, a, l, path)
		done := make(chan string, 1)
		go func() { _, code := s.read(ctx, "/x", 0, 1); done <- code }()
		var q wire.Request
		check(t, wire.Read(p, &q))
		if q.Op != "file" {
			t.Fatal(q)
		}
		return done
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := hang(ctx, "/x")
	second := hang(t.Context(), "/y")
	probe1 := hang(t.Context(), "")
	probe2 := hang(t.Context(), "")
	for _, path := range []string{"/z", ""} {
		wait, stop := context.WithTimeout(t.Context(), 20*time.Millisecond)
		if s, code := m.filesFrom(wait, a.ID, FileRequest{Path: path}); s != nil || code != "timeout" {
			t.Fatal(s, code)
		}
		stop()
	}
	// The other box and the first box's watcher both make progress.
	watchPeer(t, r, l, a.Instance, 7)
	for _, path := range []string{"/x", ""} {
		s, p := filePeer(t, t.Context(), m, b, other, path)
		for _, name := range []string{"/x", "/y"} {
			check(t, wire.Write(p, wire.FileReply{Chunk: &wire.FileChunk{Size: 1, Data: []byte("x"), EOF: true}}))
			c, code := s.read(t.Context(), name, 0, 1)
			if code != "" || string(c.Data) != "x" {
				t.Fatal(c, code)
			}
			var q wire.Request
			check(t, wire.Read(p, &q))
			if q.Path != name {
				t.Fatal(q)
			}
		}
		s.close()
	}
	cancel()
	if code := <-first; code == "" {
		t.Fatal("canceled read succeeded")
	}
	third := hang(t.Context(), "/x")
	done := make(chan struct{})
	go func() { m.detach(r); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stop waited for a stalled file")
	}
	for _, ch := range []<-chan string{second, third, probe1, probe2} {
		if code := <-ch; code == "" {
			t.Fatal("read after stop")
		}
	}
}

func TestFileSlotLimits(t *testing.T) {
	var p fileSlots
	take := func(id, path string) func() {
		release, code := p.take(t.Context(), fileSlot{box: id, path: path})
		if code != "" {
			t.Fatal(code)
		}
		return release
	}
	release := take("a", "/x")
	wait := func(id, path string) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		if _, code := p.take(ctx, fileSlot{box: id, path: path}); code != "timeout" {
			t.Fatal(id, path, code)
		}
	}
	wait("a", "/x")
	take("a", "/y")
	wait("a", "/z")
	take("b", "/x")
	take("c", "/x")
	wait("d", "/x")
	release()
	take("d", "/x")
}

func TestFileDownloadPlace(t *testing.T) {
	var pool fileSlots
	take := func(slot fileSlot, want string) func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		close, code := pool.take(ctx, slot)
		if code != want {
			t.Fatalf("%+v: got %q, want %q", slot, code, want)
		}
		return close
	}
	first := fileSlot{box: "a", path: "/log", download: true}
	second := fileSlot{box: "a", path: "/other", download: true}
	release := take(first, "")
	take(second, "timeout")
	take(fileSlot{box: "b", path: "/log", download: true}, "")
	for _, path := range []string{"/log", "/other"} {
		done := take(fileSlot{box: "a", path: path}, "")
		take(fileSlot{box: "a", path: "/third"}, "timeout")
		done()
	}
	release()
	take(fileSlot{box: "a", path: "/other"}, "")
	take(second, "")
}

func TestFileDownloadLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pool fileSlots
		download := func(id, path, want string) func() {
			t.Helper()
			start := time.Now()
			release, code := pool.take(t.Context(), fileSlot{box: id, path: path, download: true})
			if code != want || want != "" && time.Since(start) != 3*time.Second {
				t.Fatalf("%s %s: got %q after %v, want %q", id, path, code, time.Since(start), want)
			}
			return release
		}
		release := download("a", "/log", "")
		download("a", "/other", "box_downloading")
		download("b", "/log", "")
		download("c", "/log", "")
		download("a", "/log", "box_downloading")
		download("d", "/log", "downloads_full")
		if _, code := pool.take(t.Context(), fileSlot{box: "a", path: "/log"}); code != "" {
			t.Fatal("no place left to show the file", code)
		}
		release()
		download("d", "/log", "")
	})
}

func TestBoxFileHubRestart(t *testing.T) {
	m, f := manager(t)
	b, l := f.peer(t, m)
	admit(getRouter(t, m, b))
	open := func(m *Manager) FileResult {
		result := make(chan FileResult, 1)
		go func() { result <- m.ReadFile(t.Context(), b.ID, FileRequest{Path: "/log", Download: true}) }()
		until := time.Now().Add(4 * time.Second)
		check(t, l.SetDeadline(until))
		peer, err := l.Accept()
		check(t, err)
		t.Cleanup(func() { peer.Close() })
		check(t, peer.SetDeadline(until))
		check(t, wire.Write(peer, wire.Hello{Version: 1, Instance: b.Instance}))
		check(t, wire.Read(peer, new(wire.Hello)))
		var q wire.Request
		check(t, wire.Read(peer, &q))
		if q.Path != "/log" || q.Offset != 0 || q.Count != wire.MaxFileChunk {
			t.Fatal(q)
		}
		check(t, wire.Write(peer, wire.FileReply{Chunk: &wire.FileChunk{Size: wire.MaxFileChunk + 1, Data: make([]byte, wire.MaxFileChunk)}}))
		out := <-result
		if out.File.Error != "" || len(out.File.Data) != wire.MaxFileChunk {
			t.Fatal(out.File.Error)
		}
		t.Cleanup(out.Close)
		return out
	}
	old := open(m)
	// The browser has the first part of /log and hasn't asked for the next.
	preview, _ := filePeer(t, t.Context(), m, b, l, "/log")
	preview.close()
	if !m.Close() {
		t.Fatal("old hub did not release the router")
	}
	fresh := lockRoot(t, m.runtime)
	check(t, fresh.Attach(f.db))
	admit(getRouter(t, fresh, b))
	if data, code := old.Next(); code != "box_offline" || data != nil {
		t.Fatal("continued after restart", code)
	}
	open(fresh)
}
