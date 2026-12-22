package conv

import (
	"encoding/json"
	"flag"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func same(t *testing.T, a, b []transcript.Event) {
	t.Helper()
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	if string(x) != string(y) {
		t.Fatalf("events differ: %s %s", x, y)
	}
}
func TestBasicProperties(t *testing.T) {
	s := Service{Path: "../testdata/synthetic/parse-basic.jsonl", Key: "claude/test"}
	full, e := s.Tail(Budget{Turns: 999})
	if e != nil {
		t.Fatal(e)
	}
	if len(full.Events) != 4 {
		t.Fatal(full)
	}
	rng := rand.New(rand.NewSource(1))
	var events []transcript.Event
	c := transcript.Cursor{KeyH: transcript.KeyHash(s.Key), PV: claude.Version}
	for {
		page, e := s.Since(c, Budget{Bytes: 1 + rng.Intn(50)})
		if e != nil {
			t.Fatal(e)
		}
		if page.Reset != nil {
			t.Fatal(page.Reset)
		}
		events = append(events, page.Events...)
		c = page.Cursor
		if !page.More {
			break
		}
	}
	same(t, events, full.Events)
	r, _ := jsonl.Open(s.Path)
	defer r.Close()
	for off := int64(0); off < r.End; {
		page, e := s.Since(s.cursor(r, off), Budget{Bytes: 64000})
		if e != nil {
			t.Fatal(e)
		}
		var suffix []transcript.Event
		for _, ev := range full.Events {
			if ev.ID.Off >= off {
				suffix = append(suffix, ev)
			}
		}
		same(t, page.Events, suffix)
		row, _, _ := r.Next(off)
		off = row.Next
	}
	var backwards []transcript.Event
	p := transcript.Pos{KeyH: c.KeyH, Gen: c.Gen, Off: c.Off}
	for {
		page, e := s.Before(p, Budget{Turns: 1})
		if e != nil {
			t.Fatal(e)
		}
		backwards = append(page.Events, backwards...)
		if page.FromStart {
			break
		}
		p = page.Start
	}
	same(t, backwards, full.Events)
}
func TestMissingSince(t *testing.T) {
	s := Service{Path: filepath.Join(t.TempDir(), "missing"), Key: "claude/test"}
	c := transcript.Cursor{KeyH: transcript.KeyHash(s.Key), Off: 123}
	out, e := s.Since(c, Budget{})
	if e != nil || out.Cursor != c || out.Reset != nil {
		t.Fatal(out, e)
	}
	// A cursor for another key resets to this stream, as with a file.
	c.KeyH++
	out, e = s.Since(c, Budget{})
	if e != nil || out.Reset == nil || out.Reset.Reason != "foreign" || out.Cursor.KeyH != transcript.KeyHash(s.Key) || out.Cursor.Off != 0 {
		t.Fatal(out, e)
	}
}
func TestConvTorn(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	os.WriteFile(p, []byte("{\"type\":\"user\",\"message\":{\"content\":\"ok\"}}\n{\"type\":\"user\""), 0600)
	s := Service{Path: p, Key: "claude/test"}
	out, e := s.Tail(Budget{})
	if e != nil || len(out.Events) != 1 {
		t.Fatal(out, e)
	}
}

var _ = flag.Bool("update", false, "reserved for fixture regeneration")

// Many rows that show nothing, beside a part-full page, cost about their own
// size. Encoding the page again for each takes over 5 s of processor time under
// the race detector. That time, unlike time on the clock, barely grows when the
// machine is busy.
func TestManyRowsThatShowNothing(tst *testing.T) {
	text := strings.Repeat(`{"type":"assistant","message":{"content":[{"type":"text","text":"`+strings.Repeat("x", 1000)+`"}]}}`+"\n", 36)
	nothing := strings.Repeat(`{"type":"mode"}`+"\n", 4000)
	processor := func() time.Duration {
		var u syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
			tst.Fatal(err)
		}
		return time.Duration(u.Utime.Nano() + u.Stime.Nano())
	}
	for _, c := range []struct{ name, data string }{{"tail", nothing + text}, {"since", text + nothing}} {
		tst.Run(c.name, func(tst *testing.T) {
			s := Service{Path: filepath.Join(tst.TempDir(), "s.jsonl"), Key: "claude/test"}
			if err := os.WriteFile(s.Path, []byte(c.data), 0600); err != nil {
				tst.Fatal(err)
			}
			r, err := s.open()
			if err != nil {
				tst.Fatal(err)
			}
			defer r.Close()
			start := processor()
			var page Reply
			if c.name == "tail" {
				page, err = s.Tail(Budget{})
			} else {
				page, err = s.Since(s.cursor(r, 0), Budget{})
			}
			took := processor() - start
			if err != nil {
				tst.Fatal(err)
			}
			// The page covers the whole file, so a follower doesn't read them again.
			if len(page.Events) != 36 || !page.FromStart || page.Start.Off != 0 || page.Cursor.Off != r.End || page.More {
				tst.Fatalf("%d events, %v to %v, fromStart %t, more %t", len(page.Events), page.Start, page.Cursor, page.FromStart, page.More)
			}
			tst.Logf("%v of processor time", took)
			if took > 5*time.Second {
				tst.Errorf("took %v", took)
			}
		})
	}
}

// A cursor moves past rows that show nothing only while the page, with that
// cursor, still fits: more offset digits and "more":false make it longer.
func TestSinceRowsThatShowNothingAtBudget(tst *testing.T) {
	data := `{"type":"assistant","message":{"content":[{"type":"text","text":"x"}]}}` + "\n" + strings.Repeat(`{"type":"mode"}`+"\n", 700)
	s := Service{Path: filepath.Join(tst.TempDir(), "s.jsonl"), Key: "claude/test"}
	if err := os.WriteFile(s.Path, []byte(data), 0600); err != nil {
		tst.Fatal(err)
	}
	r, err := s.open()
	if err != nil {
		tst.Fatal(err)
	}
	defer r.Close()
	first, err := s.Since(s.cursor(r, 0), Budget{Bytes: 1})
	if err != nil {
		tst.Fatal(err)
	}
	// The cursor gains a fourth digit and then a fifth on the way to the end.
	ends := map[int64]bool{}
	for extra := range 8 {
		limit := replyBytes(first) + extra
		page, err := s.Since(s.cursor(r, 0), Budget{Bytes: limit})
		if err != nil {
			tst.Fatal(err)
		}
		ends[page.Cursor.Off] = true
		if n := replyBytes(page); n > limit {
			tst.Errorf("budget %d: page of %d bytes", limit, n)
		}
		previous, ok, err := r.Prev(page.Cursor.Off)
		if err != nil || !ok {
			tst.Fatal(ok, err)
		}
		shorter := page
		shorter.Cursor, shorter.More = s.cursor(r, previous.Off), true
		if previous.Off > first.Cursor.Off && replyBytes(shorter) >= limit {
			tst.Errorf("budget %d: cursor went past a full page to %d", limit, page.Cursor.Off)
		}
		if !page.More {
			continue
		}
		row, ok, err := r.Next(page.Cursor.Off)
		if err != nil || !ok {
			tst.Fatal(ok, err)
		}
		longer := page
		longer.Cursor, longer.More = s.cursor(r, row.Next), row.Next < r.End
		if replyBytes(page) < limit && replyBytes(longer) <= limit {
			tst.Errorf("budget %d: cursor stopped at %d, the next row fits", limit, page.Cursor.Off)
		}
	}
	if len(ends) < 3 || !ends[r.End] {
		tst.Errorf("the budgets should end pages at different rows, and at the end: %v", ends)
	}
}

// The limit on raw bytes read for one page counts rows that show nothing too.
func TestSinceRowsThatShowNothingAtRawBudget(tst *testing.T) {
	nothing := `{"type":"mode","pad":"` + strings.Repeat("x", 1<<20) + `"}` + "\n"
	data := `{"type":"assistant","message":{"content":[{"type":"text","text":"x"}]}}` + "\n" + strings.Repeat(nothing, 18)
	s := Service{Path: filepath.Join(tst.TempDir(), "s.jsonl"), Key: "claude/test"}
	if err := os.WriteFile(s.Path, []byte(data), 0600); err != nil {
		tst.Fatal(err)
	}
	r, err := s.open()
	if err != nil {
		tst.Fatal(err)
	}
	defer r.Close()
	page, err := s.Since(s.cursor(r, 0), Budget{})
	if err != nil {
		tst.Fatal(err)
	}
	if got := page.Cursor.Off; !page.More || got < jsonl.RawBudget || got >= jsonl.RawBudget+int64(len(nothing)) {
		tst.Fatalf("cursor at %d, more %t", got, page.More)
	}
}

// A row too big for the frame by itself becomes a notice, and the page is then
// measured as it now is, so the row beside it still fits.
func TestRowBesideOneTooBigForTheFrame(tst *testing.T) {
	line := func(n int) string {
		return `{"type":"assistant","message":{"content":[{"type":"text","text":"` + strings.Repeat("x", n) + `"}]}}` + "\n"
	}
	b := Budget{EnvelopeBytes: 55000} // leaves about 10 KiB, under the 16 KiB a text is cut to
	for _, c := range []struct{ name, data string }{{"tail", line(1) + line(30<<10)}, {"since", line(30<<10) + line(1)}} {
		s := Service{Path: filepath.Join(tst.TempDir(), "s.jsonl"), Key: "claude/test"}
		if err := os.WriteFile(s.Path, []byte(c.data), 0600); err != nil {
			tst.Fatal(err)
		}
		r, err := s.open()
		if err != nil {
			tst.Fatal(err)
		}
		defer r.Close()
		var page Reply
		if c.name == "tail" {
			page, err = s.Tail(b)
		} else {
			page, err = s.Since(s.cursor(r, 0), b)
		}
		if err != nil {
			tst.Fatal(err)
		}
		if len(page.Events) != 2 {
			tst.Errorf("%s: %d events, want the notice and the small row", c.name, len(page.Events))
		}
	}
}
