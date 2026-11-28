package transcript_test

import (
	"bytes"
	"encoding/json"
	"flag"
	t "github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/claude"
	"github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/jsonl"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite synthetic and attributed fixture event goldens")

func TestGoldensAndSuffixP2(test *testing.T) {
	if *update {
		workspace := os.Getenv("BUILD_WORKSPACE_DIRECTORY")
		if workspace == "" {
			test.Fatal("regenerate goldens with bazel run //internal/transcript:transcript_test -- -test.run=^TestGoldensAndSuffixP2$ -update")
		}
		test.Chdir(filepath.Join(workspace, "internal/transcript"))
	}
	var paths []string
	filepath.WalkDir("testdata", func(path string, d os.DirEntry, e error) error {
		if e == nil && !d.IsDir() && strings.HasSuffix(path, ".jsonl") {
			paths = append(paths, path)
		}
		return nil
	})
	for _, path := range paths {
		test.Run(filepath.Base(path), func(test *testing.T) {
			r, e := jsonl.Open(path)
			if e != nil {
				test.Fatal(e)
			}
			defer r.Close()
			parse := func(start int64) []t.Event {
				out := []t.Event{}
				for off := start; ; {
					row, ok, e := r.Next(off)
					if e != nil {
						test.Fatal(e)
					}
					if !ok {
						break
					}
					v, e := t.Decode(row.Data)
					if e != nil {
						test.Fatal(e)
					}
					t.Redact(v, nil)
					parseRow := claude.Parse
					if strings.Contains(path, "/codex/") {
						parseRow = codex.Parse
					}
					events := parseRow(v, t.Context{Off: row.Off, Subagent: strings.Contains(path, "sidechain")})
					t.Trim(events, "golden", "0123456789abcdef")
					out = append(out, events...)
					off = row.Next
				}
				return out
			}
			full := parse(0)
			if strings.Contains(path, "/codex/rewind/") && strings.Contains(filepath.Base(path), "_") {
				if len(full) == 0 || full[0].Boundary == nil || full[0].Boundary.Type != "rewound" {
					test.Fatal("segment lacks rewind boundary")
				}
			}
			var wire bytes.Buffer
			for _, ev := range full {
				b, e := json.Marshal(ev)
				if e != nil {
					test.Fatal(e)
				}
				wire.Write(b)
				wire.WriteByte('\n')
			}
			gold := strings.TrimSuffix(path, ".jsonl") + ".events.json"
			if *update {
				if e = os.WriteFile(gold, wire.Bytes(), 0600); e != nil {
					test.Fatal(e)
				}
			}
			want, e := os.ReadFile(gold)
			if e != nil {
				test.Fatal(e)
			}
			if !bytes.Equal(wire.Bytes(), want) {
				test.Fatalf("golden mismatch %s", gold)
			}
			for off := int64(0); off < r.End; {
				got := parse(off)
				suffix := []t.Event{}
				for _, ev := range full {
					if ev.ID.Off >= off {
						suffix = append(suffix, ev)
					}
				}
				a, _ := json.Marshal(got)
				b, _ := json.Marshal(suffix)
				if !bytes.Equal(a, b) {
					test.Fatal("suffix mismatch")
				}
				row, _, _ := r.Next(off)
				off = row.Next
			}
		})
	}
}
