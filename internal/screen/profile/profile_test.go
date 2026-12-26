package profile

import (
	"encoding/json"
	"github.com/afq984/noclip/internal/screen"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCaptures(t *testing.T) {
	expected := map[string]string{"claude/permission-bash": "permission", "claude/permission-edit": "permission", "claude/permission-write": "permission", "claude/permission-webfetch": "permission", "claude/permission-wrapped": "permission", "claude/plan": "plan", "claude/trust": "trust", "claude/question": "question", "claude/wizard": "question", "claude/multi": "fallback", "codex/exec": "permission", "codex/exec-two": "permission", "codex/exec-wrapped": "permission", "codex/patch": "permission", "codex/notes": "question", "codex/question": "question", "codex/wizard": "question", "claude/submit": "question"}
	paths, e := filepath.Glob("../../../testdata/collie/*/*.txt")
	if e != nil || len(paths) == 0 {
		t.Fatal("missing fixtures", e)
	}
	for _, path := range paths {
		name := filepath.Base(filepath.Dir(path)) + "/" + strings.TrimSuffix(filepath.Base(path), ".txt")
		t.Run(name, func(t *testing.T) {
			b, e := os.ReadFile(path)
			if e != nil {
				t.Fatal(e)
			}
			p := For(strings.Split(name, "/")[0])
			v := p.Analyze(screen.Parse(string(b)))
			if kind, ok := expected[name]; ok {
				if kind == "none" {
					if v.Dialog != nil {
						t.Fatal("unsupported dialog parsed")
					}
				} else if kind == "fallback" {
					if v.Dialog == nil || v.Dialog.Parsed {
						t.Fatal("multi-select must fall back")
					}
				} else if v.Dialog == nil || !v.Dialog.Parsed || v.Dialog.Kind != kind {
					t.Fatalf("want %s: %+v", kind, v)
				}
			} else {
				if !v.Input.Found {
					t.Fatalf("input box missing: %+v", v)
				}
				if strings.HasSuffix(name, "empty") != v.Input.Empty {
					t.Fatal("empty input classification", v.Input)
				}
			}
			if d := v.Dialog; d != nil {
				for _, i := range v.Volatile {
					if i >= d.Rows[0] && i < d.Rows[1] {
						t.Fatal("volatile dialog row")
					}
				}
				if d.Parsed {
					for _, o := range d.Options {
						if strings.Contains(strings.ToLower(o.Label), "don't ask") || strings.Contains(o.Label, "auto mode") {
							if o.Role != "approve_always" {
								t.Fatal("persistent option", o)
							}
						}
					}
				}
			}
			wire, _ := json.MarshalIndent(v, "", "  ")
			gold := strings.TrimSuffix(path, ".txt") + ".analysis.json"
			if os.Getenv("COORD_UPDATE_GOLDEN") == "1" {
				if e = os.WriteFile(gold, append(wire, '\n'), 0644); e != nil {
					t.Fatal(e)
				}
			}
			want, e := os.ReadFile(gold)
			if e != nil {
				t.Fatal(e)
			}
			if strings.TrimSpace(string(want)) != string(wire) {
				t.Fatalf("analysis differs from %s", gold)
			}
		})
	}
}
func TestHashAndVolatile(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		t.Run(kind, func(t *testing.T) {
			path := "../../../testdata/collie/" + kind + "/"
			name := "permission-bash"
			glyph := "❯"
			if kind == "codex" {
				name = "exec"
				glyph = "›"
			}
			b, e := os.ReadFile(path + name + ".txt")
			if e != nil {
				t.Fatal(e)
			}
			rows := screen.Parse(string(b)).Text()
			p := For(kind)
			a := p.Analyze(screen.Parse(strings.Join(rows, "\n")))
			if a.Dialog == nil {
				t.Fatal("no dialog")
			}
			moved := append(screen.Text{}, rows...)
			found := false
			for i, row := range moved {
				if strings.Contains(row, glyph+" 1.") {
					moved[i] = strings.Replace(row, glyph, " ", 1)
					found = true
				}
				if strings.Contains(row, "  2.") {
					moved[i] = strings.Replace(row, "  2.", glyph+" 2.", 1)
				}
			}
			if !found {
				t.Fatal("no pointer")
			}
			v := p.Analyze(screen.Parse(strings.Join(moved, "\n")))
			if v.Dialog == nil || v.Dialog.Hash != a.Dialog.Hash || v.Dialog.Exact == a.Dialog.Exact {
				t.Fatal("pointer hash binding", a.Dialog, v.Dialog)
			}
		})
	}
	p := For("claude")
	rows := screen.Text{"answer", "✻ Thinking… (1s)", "──────────", "❯", "──────────", "footer"}
	a := p.Analyze(screen.Parse(strings.Join(rows, "\n")))
	rows[1] = "✻ Thinking… (2s)"
	rows[3] = "❯ local draft"
	b := p.Analyze(screen.Parse(strings.Join(rows, "\n")))
	if a.Stable != b.Stable || !a.Input.Empty || b.Input.Empty {
		t.Fatal("draft/spinner stable hash", a, b)
	}
	rows[5] = "plan mode on"
	if p.Analyze(screen.Parse(strings.Join(rows, "\n"))).Stable == b.Stable {
		t.Fatal("mode/footer must participate in stable aim")
	}
	if reflect.DeepEqual(For("generic").Analyze(screen.Parse(strings.Join(rows, "\n"))).Volatile, []int{1}) {
		t.Fatal("generic must ignore nothing")
	}
}
func TestPaste(t *testing.T) {
	for _, v := range []struct {
		agent, text string
		p           screen.Paste
		want        bool
	}{{"claude", "a\nb", screen.Paste{Lines: 1}, true}, {"claude", "a\nb", screen.Paste{Lines: 2}, false}, {"claude", "head\nb", screen.Paste{Lines: 1, Fragment: "head"}, true}, {"claude", "a", screen.Paste{Fragment: "other"}, false}, {"codex", "你好🙂", screen.Paste{Chars: 3}, true}, {"codex", "你好🙂", screen.Paste{Chars: 9}, false}} {
		if got := For(v.agent).PasteMatches(v.text, v.p); got != v.want {
			t.Fatal(v, got)
		}
	}
}

func TestMCPAndUnsupportedShapes(t *testing.T) {
	p := For("claude")
	text := "──────────\nMCP tool\nexample.run({})\nDo you want to proceed?\n❯ 1. Yes\n  2. Yes, and always allow example.run\n  3. No\nEsc to cancel"
	a := p.Analyze(screen.Parse(text))
	if a.Dialog == nil || !a.Dialog.Parsed || a.Dialog.Options[1].Role != "approve_always" {
		t.Fatal(a)
	}
	// Old quoted dialogs followed by a live composer are never buttons.
	rows := strings.Split(text+"\noutput after the quoted dialog\n──────────\n❯\n──────────\nfooter", "\n")
	if p.Analyze(screen.Parse(strings.Join(rows, "\n"))).Dialog != nil {
		t.Fatal("quoted dialog detected")
	}
}

// Synthetic ANSI fixtures use measured composer layouts and undimmed typed text.
// They need no running agent and exercise the same Convert path as live reads.
func TestStyledInput(t *testing.T) {
	for _, c := range []struct {
		name, agent, ansi, text string
		empty                   bool
		paste                   *screen.Paste
	}{
		{"suggestion", "claude", "\x1b[0m\x1b[2mTry checking the logs\x1b[0m", "", true, nil},
		{"drawn-suggestion-cursor", "claude", "\x1b[0m\x1b[7mi\x1b[0m\x1b[2mnspect the imaginary moon cheese\x1b[0m", "", true, nil},
		{"cursor-in-typed-text", "claude", "ins\x1b[7mp\x1b[0mect", "inspect", false, nil},
		{"cursor-before-undimmed-text", "claude", "\x1b[7mi\x1b[0mnspect", "inspect", false, nil},
		{"empty-drawn-cursor", "claude", "\x1b[7m \x1b[0m", "", true, nil},
		{"cursor-before-dim-paste", "claude", "\x1b[7mi\x1b[0m\x1b[2m[Pasted text #1 +2 lines]\x1b[0m", "", false, &screen.Paste{Lines: 2}},
		{"cursor-on-paste-marker", "claude", "\x1b[7m[\x1b[0m\x1b[2mPasted text #1 +2 lines]\x1b[0m", "", false, &screen.Paste{Lines: 2}},
		{"typed-before-cursor-completion", "claude", "a\x1b[7mi\x1b[0m\x1b[2mnspect\x1b[0m", "ai", false, nil},
		{"typed-after-cursor-completion", "claude", "\x1b[7mi\x1b[0m\x1b[2mnspect\x1b[0m draft", "draft", false, nil},
		{"cursor-after-extra-space", "claude", " \x1b[7mi\x1b[0m\x1b[2mnspect\x1b[0m", "i", false, nil},
		{"cursor-before-dim-space", "claude", "\x1b[7mi\x1b[0m\x1b[2m nspect\x1b[0m", "i", false, nil},
		{"cursor-on-continuation", "claude", "\x1b[2msuggestion\x1b[0m\n \x1b[7mi\x1b[0m\x1b[2mnspect\x1b[0m", "i", false, nil},
		{"typed", "claude", "Try checking the logs", "Try checking the logs", false, nil},
		{"completion", "claude", "/rev\x1b[2miew the changes\x1b[0m", "/rev", false, nil},
		{"multiline", "claude", "first line\n  second line\n\n  third line", "first line\nsecond line\n\nthird line", false, nil},
		{"dim-continuation", "claude", "\x1b[2mTry checking\n  the logs\x1b[0m", "", true, nil},
		{"typed-continuation", "claude", "\x1b[2mTry checking\x1b[0m\n  actual draft", "actual draft", false, nil},
		{"paste", "claude", "[Pasted text #1 +2 lines]", "[Pasted text #1 +2 lines]", false, &screen.Paste{Lines: 2}},
		{"dim-paste", "claude", "\x1b[2m[Pasted text #1 +2 lines]\x1b[0m", "", false, &screen.Paste{Lines: 2}},
		{"dim-paste-no-lines", "claude", "\x1b[2m[Pasted text #2]\x1b[0m", "", false, &screen.Paste{}},
		{"paste-fragment", "claude", "[Pasted text #1 +2 lines] head\x1b[2m suggestion\x1b[0m", "[Pasted text #1 +2 lines] head", false, &screen.Paste{Lines: 2, Fragment: "head"}},
		{"dim-paste-fragment", "claude", "\x1b[2m[Pasted text #1 +2 lines]\x1b[0m head\x1b[2m suggestion\x1b[0m", "head", false, &screen.Paste{Lines: 2, Fragment: "head"}},
		{"empty", "claude", "", "", true, nil},
		{"spaces", "claude", " \u2003 \n  ", "", true, nil},
		{"placeholder", "codex", "\x1b[48;5;236m\x1b[2mAsk Codex to do anything\x1b[0m", "", true, nil},
		{"different-placeholder", "codex", "\x1b[2mInvestigate yesterday's results\x1b[0m", "", true, nil},
		{"other-old-placeholder", "codex", "\x1b[2mFind and fix a bug in @filename\x1b[0m", "", true, nil},
		{"typed", "codex", "Investigate yesterday's results", "Investigate yesterday's results", false, nil},
		{"typed-placeholder-words", "codex", "Ask Codex to do anything", "Ask Codex to do anything", false, nil},
		{"typed-other-placeholder-words", "codex", "Find and fix a bug in @filename", "Find and fix a bug in @filename", false, nil},
		{"completion", "codex", "/rev\x1b[2miew\x1b[0m", "/rev", false, nil},
		{"multiline", "codex", "first\n  second", "first\nsecond", false, nil},
		{"dim-continuation", "codex", "\x1b[2mTry checking\n  the logs\x1b[0m", "", true, nil},
		{"paste", "codex", "[Pasted Content 42 chars] #1", "[Pasted Content 42 chars] #1", false, &screen.Paste{Chars: 42}},
		{"dim-paste", "codex", "\x1b[2m[Pasted Content 42 chars] #1\x1b[0m", "", false, &screen.Paste{Chars: 42}},
		{"dim-paste-fragment", "codex", "head \x1b[2m[Pasted Content 42 chars] #1 suggestion\x1b[0m", "head", false, &screen.Paste{Chars: 42, Fragment: "head"}},
		{"empty", "codex", "", "", true, nil},
	} {
		t.Run(c.agent+"/"+c.name, func(t *testing.T) {
			ansi := "answer\n──────────\n  ❯ " + c.ansi + "\n──────────\nfooter"
			if c.agent == "codex" {
				ansi = "answer\n\x1b[1m›\x1b[0m " + c.ansi + "\n\n  gpt-6 · /tmp/project\n  ? for shortcuts"
			}
			snap := screen.Convert("t", ansi, For(c.agent), false, "idle")
			v := snap.Analysis.Input
			if !v.Found || v.Empty != c.empty || v.Text != c.text || !reflect.DeepEqual(v.Paste, c.paste) {
				t.Fatalf("input: %+v, paste: %+v; want empty=%v text=%q paste=%+v", v, v.Paste, c.empty, c.text, c.paste)
			}
			if f := snap.Frame.Analysis.Input; !f.Found || f.Empty != c.empty {
				t.Fatalf("frame input: %+v", f)
			}
		})
	}
}

func TestCodexFramedEditors(t *testing.T) {
	const border = "────────────"
	for _, c := range []struct{ body, text string }{
		{"\x1b[2mSuggestion\x1b[0m", ""},
		{"first\n  second", "first\nsecond"},
		{border, border},
	} {
		editor := border + "\n› " + c.body + "\n" + border + "\n"
		input := For("codex").Analyze(screen.Parse(editor + "  ? for shortcuts")).Input
		if !input.Found || input.Text != c.text || input.Empty != (c.text == "") {
			t.Errorf("prompt %q: %+v", c.body, input)
		}
		notes := "Question 1/1 (1 unanswered)\nWhich?\n  1. Blue\n› 2. None of the above  Optionally, add details in notes (tab)\n" + editor + "  tab or esc to clear notes | enter to submit answer"
		field := For("codex").Analyze(screen.Parse(notes)).AnswerField
		if field == nil || field.Text != c.text {
			t.Errorf("notes %q: %+v", c.body, field)
		}
	}
}
