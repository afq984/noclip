package filelink

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSharedGrammar(t *testing.T) {
	fixture, err := os.ReadFile("../../web/lit/testdata/file-links.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Body  string
		Links []struct {
			Label, Target, Path, Error string
			Position                   Position
		}
	}
	if err := json.Unmarshal(fixture, &cases); err != nil {
		t.Fatal(err)
	}
	for _, example := range cases {
		links := Find(example.Body)
		if len(links) != len(example.Links) {
			t.Fatalf("%q: got %+v, want %d links", example.Body, links, len(example.Links))
		}
		for i, link := range links {
			want := example.Links[i]
			if link.Label != want.Label || link.Target != want.Target {
				t.Fatalf("got %+v, want %+v", link, want)
			}
			path, pos, err := Resolve(link.Target, "/fixtures/work", "/fixtures/profile")
			if want.Error != "" {
				if err == nil || !strings.Contains(err.Error(), want.Error) {
					t.Fatalf("%q: got %v, want %q", link.Target, err, want.Error)
				}
				continue
			}
			wantPath := want.Path
			switch {
			case strings.HasPrefix(wantPath, "~/"):
				wantPath = "/fixtures/profile/" + wantPath[2:]
			case !strings.HasPrefix(wantPath, "/"):
				wantPath = "/fixtures/work/" + wantPath
			}
			if path != wantPath || pos != want.Position || err != nil {
				t.Fatalf("%q: got path %q and position %+v (%v), want %q and %+v", link.Target, path, pos, err, wantPath, want.Position)
			}
		}
	}
}

func TestLongHostileMarkdown(t *testing.T) {
	start := time.Now()
	hostile := strings.Repeat("[![](", 100_000) + "[ignored](file:/ignored)"
	bounded := strings.Repeat("[![](", 390)
	links := Find(hostile + "\n" + bounded + "\n[shown](a.txt)")
	if len(links) != 1 || links[0].Target != "a.txt" || time.Since(start) > time.Second {
		t.Fatalf("hostile line produced %+v in %s", links, time.Since(start))
	}
}

func TestCodeSpans(t *testing.T) {
	got := Code("A `one` and ``t`wo``, \\`not and `open\n\n```\n`fenced`\n```\n[`three`](x) `four\nfive`")
	if want := []string{"one", "t`wo", "three", "four\nfive"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}
