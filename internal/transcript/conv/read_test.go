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
	"testing"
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
