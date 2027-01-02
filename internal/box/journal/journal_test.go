package journal

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
	"golang.org/x/sys/unix"
)

func pipe(t *testing.T, b *Budget, text string) (*Stream, *os.File) {
	t.Helper()
	s, w, err := b.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	if _, err := w.WriteString(text); err != nil {
		t.Fatal(err)
	}
	return s, w
}

func await(t *testing.T, s *Stream, want string) wire.Reply {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		r := s.Read(0, 0)
		if string(r.Data) == want {
			return r
		}
		if time.Now().After(deadline) || r.Error != "" {
			t.Fatalf("want %q, got %+v", want, r)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSharedCap(t *testing.T) {
	b := New(t.TempDir(), 7)
	first, w := pipe(t, b, "abc")
	w.Close()
	await(t, first, "abc")
	second, w := pipe(t, b, "defghi")
	if !await(t, second, "defg").Full {
		t.Fatal("cap not reported")
	}
	if n, err := unix.IoctlGetInt(int(w.Fd()), unix.TIOCINQ); err != nil || n != 2 {
		t.Fatalf("want two bytes left in pipe, got %d, err %v", n, err)
	}
	if r := first.Read(2, 3); r.Error == "" {
		t.Fatal("accepted consumption beyond read offset")
	}
	if r := first.Read(3, 3); r.Error != "" || r.First != 3 {
		t.Fatal(r)
	}
	if r := first.Read(2, 0); r.Error != "gap" || r.First != 3 {
		t.Fatalf("silent gap: %+v", r)
	}
	w.Close()
	await(t, second, "defghi")
	if r := second.Read(6, 6); r.Error != "" {
		t.Fatal(r)
	}
}

func TestTruncatedJournal(t *testing.T) {
	s, w := pipe(t, New(t.TempDir(), 64), "bytes")
	w.Close()
	await(t, s, "bytes")
	awaitEOF(t, s, 5)
	defer s.file.Close()
	if err := s.file.Truncate(2); err != nil {
		t.Fatal(err)
	}
	before := s.Wait(0, 0)
	if r := s.Read(0, 0); r.Error == "" || len(r.Data) != 0 {
		t.Fatalf("silent gap: %+v", r)
	}
	if st := s.Status(); !st.Gap || st.EOF || s.Wait(before, 0) <= before {
		t.Fatalf("missing gap notification: %+v", st)
	}
}

func awaitEOF(t *testing.T, s *Stream, end int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !s.Read(end, 0).EOF {
		if time.Now().After(deadline) {
			t.Fatal("no EOF")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestEOFAtCap(t *testing.T) {
	b := New(t.TempDir(), 3)
	s, w := pipe(t, b, "abc")
	await(t, s, "abc")
	w.Close()
	empty, other := pipe(t, b, "")
	other.Close()
	awaitEOF(t, s, 3)
	awaitEOF(t, empty, 0)
	if r := s.Read(3, 3); r.Error != "" {
		t.Fatal(r)
	}
}

func TestProbe(t *testing.T) {
	b := New(t.TempDir(), 1)
	if err := b.Probe(); err != nil {
		t.Fatal(err)
	}
	if b.free != 1 || b.counter != 0 {
		t.Fatal("probe affected journal state")
	}
	b.splice = func(src, dst, n int) (int64, error) { return -1, unix.EOPNOTSUPP }
	if err := b.Probe(); !errors.Is(err, unix.EOPNOTSUPP) {
		t.Fatalf("unsupported splice: %v", err)
	}
	b.splice = transfer
	b.fallocate = func(int, uint32, int64, int64) error { return unix.EOPNOTSUPP }
	if err := b.Probe(); !errors.Is(err, unix.EOPNOTSUPP) {
		t.Fatalf("unsupported hole punch: %v", err)
	}
	s, w := pipe(t, b, "a")
	defer s.Forget()
	w.Close()
	await(t, s, "a")
	if r := s.Read(1, 1); r.Error == "" {
		t.Fatal("confirmed despite hole punch error")
	}
	if r := s.Read(0, 0); !r.Full || string(r.Data) != "a" {
		t.Fatalf("failed confirmation lost output: %+v", r)
	}
}

func TestStorageFailures(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		persistent bool
	}{
		{"memory", unix.ENOMEM, false},
		{"space", unix.ENOSPC, false},
		{"quota", unix.EDQUOT, false},
		{"transientIO", unix.EIO, false},
		{"persistentIO", unix.EIO, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := New(t.TempDir(), 8)
			attempts := 0
			b.splice = func(src, dst, n int) (int64, error) {
				attempts++
				if attempts == 1 || tc.persistent {
					return -1, tc.err
				}
				return transfer(src, dst, n)
			}
			s, w := pipe(t, b, "test")
			defer s.Forget()
			w.Close()
			first := b.Wait(0, 2*time.Second)
			if st := s.Status(); !st.Full || st.End != 0 || st.Gap || st.EOF {
				t.Fatal(st)
			}
			if next := b.Wait(first, 4*time.Second); next <= first {
				t.Fatal("no change after retry")
			}
			if tc.persistent {
				deadline := time.Now().Add(2 * time.Second)
				for !s.Status().Gap && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if r := s.Read(0, 0); r.Error == "" || !s.Status().Gap || r.EOF {
					t.Fatal(r)
				}
			} else {
				await(t, s, "test")
				awaitEOF(t, s, 4)
				if st := s.Status(); st.Full || st.Gap || !st.EOF || st.End != 4 {
					t.Fatal(st)
				}
			}
		})
	}
}

func TestForgetRefundOnce(t *testing.T) {
	b := New(t.TempDir(), 4)
	s, _ := pipe(t, b, "12345678")
	await(t, s, "1234")
	if r := s.Read(1, 1); r.Error != "" {
		t.Fatal(r)
	}
	s.Forget()
	s.Forget()
	b.space.L.Lock()
	defer b.space.L.Unlock()
	if b.free != 4 {
		t.Fatalf("free %d, want 4", b.free)
	}
}

func TestConsumptionNotifications(t *testing.T) {
	b := New(t.TempDir(), 4)
	s, w := pipe(t, b, "1234")
	w.Close()
	awaitEOF(t, s, 4)
	before := b.Wait(0, 0)
	if r := s.Read(2, 2); r.Error != "" || r.Full {
		t.Fatal(r)
	}
	freed := b.Wait(before, 0)
	if freed <= before {
		t.Fatal("missing notification when the cap cleared")
	}
	if r := s.Read(4, 4); r.Error != "" {
		t.Fatal(r)
	}
	if after := b.Wait(freed, 0); after != freed {
		t.Fatalf("ordinary confirmation changed counter from %d to %d", freed, after)
	}
}

func awaitStatus(t *testing.T, s *Stream, want wire.Stream) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s.Status() != want {
		if time.Now().After(deadline) {
			t.Fatalf("got %+v, want %+v", s.Status(), want)
		}
		time.Sleep(time.Millisecond)
	}
}

// A stream at its own cap pauses alone, and isn't reported as full.
func TestStreamCap(t *testing.T) {
	b := New(t.TempDir(), 10)
	if b.perStream != 64<<20 {
		t.Fatalf("a stream may hold %d bytes, want 64 MiB", b.perStream)
	}
	b.perStream = 4
	s, w := pipe(t, b, "abcdefghi")
	defer s.Forget()
	awaitStatus(t, s, wire.Stream{End: 4, Paused: true})
	if n, err := unix.IoctlGetInt(int(w.Fd()), unix.TIOCINQ); err != nil || n != 5 {
		t.Fatalf("want five bytes left in pipe, got %d, err %v", n, err)
	}
	other, otherWriter := pipe(t, b, "xy")
	defer other.Forget()
	awaitStatus(t, other, wire.Stream{End: 2})

	// A read releases nothing. A confirmation makes room for as much.
	if r := s.Read(4, 0); r.Error != "" || r.Full || s.Status().End != 4 {
		t.Fatalf("%+v %+v", r, s.Status())
	}
	before := b.Wait(0, 0)
	if r := s.Read(4, 3); r.Error != "" || b.Wait(before, 0) <= before {
		t.Fatalf("no notification when the pause ended: %+v", r)
	}
	awaitStatus(t, s, wire.Stream{End: 7, Paused: true})

	// The cap of all streams still stops and reports every one.
	if _, err := otherWriter.WriteString("z"); err != nil {
		t.Fatal(err)
	}
	awaitStatus(t, other, wire.Stream{End: 3}) // leaves three
	third, _ := pipe(t, b, "123456")
	defer third.Forget()
	awaitStatus(t, third, wire.Stream{End: 3, Full: true})
	awaitStatus(t, other, wire.Stream{End: 3, Full: true})
	awaitStatus(t, s, wire.Stream{End: 7, Full: true, Paused: true})
	if r := s.Read(7, 7); r.Error != "" {
		t.Fatal(r)
	}
	w.Close()
	awaitStatus(t, s, wire.Stream{End: 9, EOF: true})
	awaitStatus(t, third, wire.Stream{End: 4, Paused: true}) // now at its own
}

func TestEOFAtStreamCap(t *testing.T) {
	b := New(t.TempDir(), 10)
	b.perStream = 4
	s, w := pipe(t, b, "abcd")
	defer s.Forget()
	awaitStatus(t, s, wire.Stream{End: 4, Paused: true})
	w.Close()
	awaitStatus(t, s, wire.Stream{End: 4, EOF: true, Paused: true})
}
