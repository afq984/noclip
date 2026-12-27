package conv

import (
	"context"
	"fmt"
	"github.com/afq984/noclip/internal/transcript"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	firstPromptRow = `{"type":"user","message":{"content":"first"}}` + "\n"
	lastPromptRow  = `{"type":"user","message":{"content":"last"}}` + "\n"
)

func oversizedPromptRow() string {
	return `{"type":"user","message":{"content":"` + strings.Repeat("x", 100) + `"}}` + "\n"
}

func TestFollowerSkipsOversizedRows(t *testing.T) {
	large := oversizedPromptRow()
	want := []string{"first", "row-too-large", "last"}
	for _, tc := range []struct {
		name   string
		chunks []string
	}{
		{"single scan", []string{firstPromptRow + large + lastPromptRow}},
		{"growth", []string{firstPromptRow, large, lastPromptRow}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "transcript")
			file, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			s := Service{Path: path, maxRow: 64}
			var f Follower
			var got []string
			resets := 0
			for i, chunk := range tc.chunks {
				if _, err := file.WriteString(chunk); err != nil {
					t.Fatal(err)
				}
				err := f.Scan(context.Background(), s, func() { resets++ }, func(ev transcript.Event) {
					switch {
					case ev.Kind == "user" && ev.User != nil:
						got = append(got, ev.User.Text)
					case ev.Kind == "notice" && ev.Notice != nil && ev.ID.Off == int64(len(firstPromptRow)):
						got = append(got, ev.Notice.Code)
					default:
						t.Fatalf("unexpected event: %+v", ev)
					}
				})
				wantSoFar := want
				if len(tc.chunks) > 1 {
					wantSoFar = want[:i+1]
				}
				if err != nil || resets != 1 || !slices.Equal(got, wantSoFar) {
					t.Fatalf("scan %d: got %v, want %v, resets %d: %v", i, got, wantSoFar, resets, err)
				}
			}
		})
	}
}

func TestFollowerIdleMinuteAndGrowthReads(t *testing.T) {
	for _, size := range []int{1 << 20, 33 << 20} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "transcript")
			row := `{"type":"user","message":{"content":"synthetic"}}` + "\n"
			data := strings.Repeat(row, size/len(row))
			put(t, path, data)
			var reads int64
			s := Service{Path: path, Key: "claude/" + sid, readBytes: func(n int64) { reads += n }}
			var prompts int
			var f Follower
			scan := func() {
				t.Helper()
				if e := f.Scan(context.Background(), s, func() { prompts = 0 }, func(ev transcript.Event) {
					if ev.User != nil {
						prompts++
					}
				}); e != nil {
					t.Fatal(e)
				}
			}
			scan()
			if reads > int64(len(data))+100<<10 {
				t.Fatalf("overlapping scan read-ahead: %d bytes for %d", reads, len(data))
			}
			initialPrompts := prompts
			reads = 0
			// Simulate sixty seconds at the fastest transcript polling cadence.
			for tick := 0; tick < 120; tick++ {
				scan()
			}
			if reads != 0 || prompts != initialPrompts {
				t.Fatalf("idle minute: %d bytes, %d prompts", reads, prompts)
			}
			var cache SummaryCache
			if _, e := cache.Summary(context.Background(), s); e != nil {
				t.Fatal(e)
			}
			reads = 0
			for tick := 0; tick < 120; tick++ {
				v, e := cache.Summary(context.Background(), s)
				if e != nil || v.Prompts != initialPrompts {
					t.Fatal(v, e)
				}
			}
			if reads != 0 {
				t.Fatalf("summary idle minute: %d bytes", reads)
			}
			out, e := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = out.WriteString(row); e != nil {
				t.Fatal(e)
			}
			out.Close()
			scan()
			if prompts != initialPrompts+1 || reads > 100<<10 {
				t.Fatalf("append: %d bytes, %d prompts", reads, prompts)
			}
		})
	}
}

func TestSummaryCacheLargeHistoryPolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript")
	f, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	first := `{"type":"user","message":{"content":"first"}}` + "\n"
	f.WriteString(first)
	if _, e := f.Seek(65<<20, 0); e != nil {
		t.Fatal(e)
	}
	f.WriteString("\n" + `{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"content":"last"}}` + "\n")
	f.Close()
	var reads int64
	s := Service{Path: path, Key: "claude/" + sid, readBytes: func(n int64) { reads += n }}
	want, e := s.Summary(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	var c SummaryCache
	for n := 0; n < 3; n++ {
		reads = 0
		got, e := c.Summary(context.Background(), s)
		if e != nil || got != want || got.Prompts != -1 {
			t.Fatal(got, want, e)
		}
		if n > 0 && reads != 0 {
			t.Fatalf("large idle summary read %d bytes", reads)
		}
	}
}

func TestSummaryCacheMutations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript")
	s := Service{Path: path, Key: "claude/" + sid}
	var c SummaryCache
	row := func(text string) string {
		return `{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"content":"` + text + `"}}` + "\n"
	}
	check := func() {
		t.Helper()
		got, e := c.Summary(context.Background(), s)
		if e != nil {
			t.Fatal(e)
		}
		want, e := s.Summary(context.Background())
		if e != nil || got != want {
			t.Fatalf("got %+v, want %+v: %v", got, want, e)
		}
	}
	put(t, path, row("first"))
	check()
	// A torn row must not advance the complete-row cursor.
	out, e := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	out.WriteString(strings.TrimSuffix(row("second"), "\n"))
	check()
	out.WriteString("\n")
	out.Close()
	check()
	// Same-size in-place rewrite, even when mtime is restored.
	// The change time is then all that tells. A filesystem may keep it only to the tick, as
	// bcachefs does, so rewrite until it has moved.
	info, _ := os.Stat(path)
	ctime := func(i os.FileInfo) syscall.Timespec { return i.Sys().(*syscall.Stat_t).Ctim }
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		put(t, path, row("other")+row("second"))
		if e := os.Chtimes(path, info.ModTime(), info.ModTime()); e != nil {
			t.Fatal(e)
		}
		now, e := os.Stat(path)
		if e != nil || now.Size() != info.Size() || !now.ModTime().Equal(info.ModTime()) {
			t.Fatal("not the same size and mtime", e)
		}
		if ctime(now) != ctime(info) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the change time doesn't move")
		}
	}
	check()
	// Truncate, replace by inode, and rewrite the prior tail while growing.
	put(t, path, row("small"))
	check()
	put(t, path+".new", row("inode"))
	if e := os.Rename(path+".new", path); e != nil {
		t.Fatal(e)
	}
	check()
	put(t, path, row("rewrite")+row("grown"))
	check()
	// A different parser version must not reuse prior summaries.
	s.PV = "other-version"
	check()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := c.Summary(ctx, s); e != context.Canceled {
		t.Fatal(e)
	}
}

func TestFollowerCancelledScanRetriesFromStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript")
	put(t, path, strings.Repeat(`{"type":"user","message":{"content":"hello"}}`+"\n", 4))
	s := Service{Path: path, Key: "claude/" + sid}
	var f Follower
	n := 0
	reset := func() { n = 0 }
	ctx, cancel := context.WithCancel(context.Background())
	e := f.Scan(ctx, s, reset, func(transcript.Event) { n++; cancel() })
	if e != context.Canceled {
		t.Fatal(e)
	}
	if e := f.Scan(context.Background(), s, reset, func(transcript.Event) { n++ }); e != nil || n != 4 {
		t.Fatal(n, e)
	}
}
