package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// The app gets the words that an agent doesn't know, and dismisses them. What it
// names has to be what the hub has now.
func TestElsewhereRequests(t *testing.T) {
	const session = "83dfa1a1-68f1-420b-b258-e1698e6c53cf"
	f := newAPI(t)
	var told []string
	f.s.Boxes = &Boxes{Changed: func(box string) { told = append(told, box) }}
	m := newBoxMessages(t, f)
	home := t.TempDir()
	m.exec(`INSERT INTO boxes(id,label,created_at,phase,home,config_home,data_home,runtime_dir,state_dir,create_device,create_key,create_label,create_harnesses)
		VALUES('b-1','Box',1,'running',?,'/c','/d','/r','/s','phone','k','Box','[]')`, home)
	m.exec("UPDATE box_drivers SET session=?", session)
	first := `{"type":"user","uuid":"o1","parentUuid":null,"entrypoint":"sdk-cli","timestamp":"2026-12-24T01:00:00Z","message":{"role":"user","content":"Hello"}}` + "\n"
	path := filepath.Join(home, ".claude/projects/-tmp", session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(first+
		`{"type":"user","uuid":"t1","parentUuid":"o1","entrypoint":"cli","timestamp":"2026-12-24T01:00:01Z","message":{"role":"user","content":"And <now>?"}}`+"\n"+
		`{"type":"assistant","uuid":"t2","parentUuid":"t1","entrypoint":"cli","timestamp":"2026-12-24T01:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"Now."}]}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	m.exec("INSERT INTO elsewhere_said VALUES('b-1','a-1',?,'sdk-cli','t2',?,?,1,5,0)", session, len(first), len(first)+1)
	c, _ := connectWelcome(t, f)
	ask := func(what, id, said string) string {
		t.Helper()
		return answer(t, c, map[string]any{"t": "elsewhere." + what, "id": id, "box": "b-1", "agent": "a-1", "said": said})
	}
	const missing, failed = `{"code":"not_found","t":"err"}`, `{"code":"internal","t":"err"}`
	for i, want := range []struct{ what, said, answer string }{
		{"fetch", "t2", `{"said":"t2","t":"elsewhere.words","words":[{"by":"user","text":"And \u003cnow\u003e?"},{"by":"agent","text":"Now."}]}`},
		{"fetch", "t1", missing},
		{"fetch", "", missing},
		{"dismiss", "t1", missing},
		{"gone", "", ""},
		{"fetch", "t2", failed},
		{"dismiss", "t2", `{"t":"ok"}`},
		{"dismiss", "t2", `{"t":"ok"}`},
		{"fetch", "t2", missing},
	} {
		if want.what == "gone" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if got := ask(want.what, string(rune('a'+i)), want.said); got != want.answer {
			t.Errorf("%d: %s %s: %s, want %s", i, want.what, want.said, got, want.answer)
		}
	}
	if strings.Join(told, " ") != "b-1 b-1" {
		t.Error("the app's list was told of", told)
	}
}

func TestFitWords(t *testing.T) {
	kib := func(n int) string { return strings.Repeat("é", n<<9) }
	for name, tc := range map[string]struct {
		words []claude.Words
		want  string // who has how many KiB
		cut   bool
	}{
		"all of it":              {[]claude.Words{{Text: kib(20)}, {Agent: true, Text: kib(20)}}, "user 20 agent 20", false},
		"without an old answer":  {[]claude.Words{{Text: kib(10)}, {Agent: true, Text: kib(30)}, {Text: kib(1)}, {Agent: true, Text: kib(20)}}, "user 10 user 1 agent 20", true},
		"without any answer":     {[]claude.Words{{Text: kib(30)}, {Agent: true, Text: kib(30)}, {Text: kib(17)}, {Agent: true, Text: kib(2)}}, "user 30 user 17", true},
		"without old words":      {[]claude.Words{{Text: kib(30)}, {Agent: true, Text: kib(30)}, {Text: kib(40)}}, "user 40", true},
		"only the start of them": {[]claude.Words{{Agent: true, Text: kib(3)}, {Text: kib(60)}}, "user 43", true},
	} {
		fit, cut := fitWords(tc.words)
		var got []string
		for _, w := range fit {
			got = append(got, w.By, fmt.Sprint(len(w.Text)>>10))
		}
		b, _ := json.Marshal(fit)
		if strings.Join(got, " ") != tc.want || cut != tc.cut || len(b) > maxElsewhere {
			t.Errorf("%s: %q cut %t, %d bytes", name, got, cut, len(b))
		}
	}
}
