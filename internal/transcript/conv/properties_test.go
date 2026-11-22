package conv

import (
	"bytes"
	"encoding/json"
	"github.com/afq984/noclip/internal/redact"
	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the public paging API over every attributed and synthetic golden.
func TestAllFixturesChunkingAndBackward(tst *testing.T) {
	var paths []string
	filepath.WalkDir("../testdata", func(p string, d os.DirEntry, e error) error {
		if e == nil && !d.IsDir() && strings.HasSuffix(p, ".jsonl") {
			paths = append(paths, p)
		}
		return nil
	})
	for _, p := range paths {
		tst.Run(filepath.Base(p), func(tst *testing.T) {
			s := Service{Path: p, Key: "fixture", Subagent: strings.Contains(p, "sidechain"), Parser: claude.Parse, PV: claude.Version}
			if strings.Contains(p, "/codex/") {
				s.Parser = codex.Parse
				s.PV = codex.Version
			}
			full, e := s.Tail(Budget{Bytes: 1 << 30, Turns: 1 << 30})
			if e != nil {
				tst.Fatal(e)
			}
			rng := rand.New(rand.NewSource(42))
			c := t.Cursor{KeyH: t.KeyHash(s.Key), PV: s.PV, RV: redact.Version}
			forward := []t.Event{}
			for i := 0; ; i++ {
				if i > 10000 {
					tst.Fatal("no cursor progress")
				}
				page, e := s.Since(c, Budget{Bytes: 1 + rng.Intn(1000)})
				if e != nil || page.Reset != nil {
					tst.Fatal(page.Reset, e)
				}
				forward = append(forward, page.Events...)
				if page.More && page.Cursor.Off <= c.Off {
					tst.Fatal("stuck cursor")
				}
				c = page.Cursor
				if !page.More {
					break
				}
			}
			same(tst, forward, full.Events)
			backwards := []t.Event{}
			pos := t.Pos{KeyH: c.KeyH, Gen: c.Gen, Off: c.Off}
			for i := 0; ; i++ {
				if i > 10000 {
					tst.Fatal("no backward progress")
				}
				page, e := s.Before(pos, Budget{Bytes: 1 + rng.Intn(1000), Turns: 1 + rng.Intn(3)})
				if e != nil {
					tst.Fatal(e)
				}
				backwards = append(page.Events, backwards...)
				if page.FromStart {
					break
				}
				if page.Start.Off >= pos.Off {
					tst.Fatal("stuck position")
				}
				pos = page.Start
			}
			same(tst, backwards, full.Events)
		})
	}
}
func TestTornWritesEveryMode(tst *testing.T) {
	data, e := os.ReadFile("../testdata/collie/claude/parse-basic.jsonl")
	if e != nil {
		tst.Fatal(e)
	}
	p := filepath.Join(tst.TempDir(), "log")
	f, e := os.Create(p)
	if e != nil {
		tst.Fatal(e)
	}
	defer f.Close()
	s := Service{Path: p, Key: "fixture"}
	first, _ := s.Tail(Budget{})
	c := first.Cursor
	seen := []t.Event{}
	rng := rand.New(rand.NewSource(4))
	for n := 0; n < len(data); {
		k := 1 + rng.Intn(61)
		if n+k > len(data) {
			k = len(data) - n
		}
		if _, e = f.Write(data[n : n+k]); e != nil {
			tst.Fatal(e)
		}
		n += k
		page, e := s.Since(c, Budget{})
		if e != nil || page.Reset != nil {
			tst.Fatal(page.Reset, e)
		}
		seen = append(seen, page.Events...)
		c = page.Cursor
		end := bytes.LastIndexByte(data[:n], '\n') + 1
		if c.Off != int64(end) {
			tst.Fatalf("cursor %d complete end %d", c.Off, end)
		}
		tail, e := s.Tail(Budget{Bytes: 1 << 30, Turns: 1 << 30})
		if e != nil {
			tst.Fatal(e)
		}
		before, e := s.Before(t.Pos{KeyH: c.KeyH, Gen: c.Gen, Off: c.Off}, Budget{Bytes: 1 << 30, Turns: 1 << 30})
		if e != nil {
			tst.Fatal(e)
		}
		same(tst, tail.Events, seen)
		same(tst, before.Events, seen)
	}
}
func TestSinceRawBudgetAndNoCatchupReset(tst *testing.T) {
	p := filepath.Join(tst.TempDir(), "log")
	put(tst, p, "{}\n")
	s := Service{Path: p, Key: "fixture"}
	old, _ := s.Tail(Budget{})
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0600)
	drop := `{"type":"api-request-blob","blob":"` + strings.Repeat("x", 1<<20) + `"}` + "\n"
	for i := 0; i < 18; i++ {
		f.WriteString(drop)
	}
	f.WriteString(`{"type":"user","message":{"content":"caught up"}}` + "\n")
	f.Close()
	page, e := s.Since(old.Cursor, Budget{})
	if e != nil || page.Reset != nil || !page.More || len(page.Events) != 0 {
		tst.Fatal(page.Reset, page.More, e)
	}
	next, e := s.Since(page.Cursor, Budget{})
	if e != nil || next.Reset != nil || next.More || len(next.Events) != 1 {
		tst.Fatal(next.Reset, next.More, e)
	}
}
func TestBeforeRejectsForeignAndNonBoundary(tst *testing.T) {
	s := Service{Path: "../testdata/collie/claude/parse-basic.jsonl", Key: "fixture"}
	full, _ := s.Tail(Budget{})
	for _, p := range []t.Pos{{KeyH: 0, Gen: full.Stream.Gen}, {KeyH: t.KeyHash(s.Key), Gen: "0000000000000000"}, {KeyH: t.KeyHash(s.Key), Gen: full.Stream.Gen, Off: 1}} {
		if _, e := s.Before(p, Budget{}); e == nil {
			tst.Fatal("invalid position accepted", p)
		}
	}
}
func TestReadRechecksContainment(tst *testing.T) {
	root := tst.TempDir()
	p := filepath.Join(root, "log")
	put(tst, p, "{}\n")
	outside := filepath.Join(tst.TempDir(), "outside")
	put(tst, outside, `{"type":"user","message":{"content":"outside"}}`+"\n")
	s := Service{Path: p, Root: root, Key: "fixture"}
	old, _ := s.Tail(Budget{})
	os.Remove(p)
	os.Symlink(outside, p)
	page, e := s.Since(old.Cursor, Budget{})
	if e != nil || len(page.Events) != 0 || page.Cursor != old.Cursor {
		tst.Fatal("escaped read", e)
	}
	if _, e = s.Tail(Budget{}); !os.IsNotExist(e) {
		tst.Fatal(e)
	}
}
func TestTailByteBudgetMayStartMidTurn(tst *testing.T) {
	p := filepath.Join(tst.TempDir(), "log")
	put(tst, p, `{"type":"user","message":{"content":"start"}}`+"\n"+`{"type":"assistant","message":{"content":[{"type":"text","text":"long answer"}]}}`+"\n")
	page, e := (Service{Path: p, Key: "fixture"}).Tail(Budget{Bytes: 1})
	if e != nil || len(page.Events) != 1 || page.Events[0].Text == nil || page.FromStart || page.Start.Off == 0 {
		tst.Fatal(page, e)
	}
	if page.PreviousPrompt != "0:0" {
		tst.Fatalf("off-page prompt = %q", page.PreviousPrompt)
	}
	c := page.Cursor
	c.PV = "old"
	reset, err := (Service{Path: p, Key: "fixture"}).Since(c, Budget{Bytes: 1})
	if err != nil || reset.Reset == nil || reset.PreviousPrompt != page.PreviousPrompt {
		tst.Fatal(reset, err)
	}
}
func TestQuietResultAndDiffFetch(tst *testing.T) {
	p := "../testdata/synthetic/codex/code-mode.jsonl"
	s := Service{Path: p, Key: "fixture", Parser: codex.Parse, PV: codex.Version}
	page, e := s.Tail(Budget{})
	if e != nil {
		tst.Fatal(e)
	}
	quiet := page.Events[1].Result
	if quiet == nil || quiet.Text != "" || quiet.More == nil {
		tst.Fatal(quiet)
	}
	f, e := s.Fetch(quiet.More.Handle, 0, 1000)
	if e != nil || f.Text != "duplicate output\nsecond block" || f.Total != len(f.Text) {
		tst.Fatal(f, e)
	}
	var call t.Event
	for _, ev := range page.Events {
		if ev.Call != nil && ev.Call.Diff != nil {
			call = ev
		}
	}
	h := t.Handle{Pos: t.Pos{KeyH: t.KeyHash(s.Key), Gen: page.Stream.Gen, Off: call.ID.Off}, N: call.ID.N, Field: "diff"}
	f, e = s.Fetch(h.String(), 0, 0)
	if e != nil || f.Diff == nil || len(f.Diff.Files) != 2 || f.Diff.Files[0].Path != "a.go" || f.Diff.Files[1].MoveTo != "new.go" {
		tst.Fatal(f, e)
	}
	b, e := json.Marshal(f)
	if e != nil || bytes.Contains(b, []byte(`"offset"`)) {
		tst.Fatal(string(b), e)
	}
	r, _ := jsonl.Open(p)
	defer r.Close()
	if f, e = s.Fetch(t.Handle{Pos: t.Pos{KeyH: h.KeyH, Gen: r.Gen, Off: h.Off + 1}, N: h.N, Field: "diff"}.String(), 0, 0); e == nil {
		tst.Fatal("non-row handle accepted", f)
	}
}
