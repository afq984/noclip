package codex

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// untrusted is Codex's own warning about these folders, a marked one with a "!" before it.
func untrusted(folders ...string) string {
	text := "Project-local config, hooks, and exec policies are disabled in the following folders until the project is trusted, but skills still load.\n"
	for i, folder := range folders {
		folder, marked := strings.CutPrefix(folder, "!")
		text += fmt.Sprintf("    %d. %s/.codex\n", i+1, folder)
		if marked {
			text += "       " + folder + " is marked as untrusted in the effective configuration. To load project-local config, hooks, and exec policies, update its trust setting. If that setting is managed by your organization, contact your administrator.\n"
		} else {
			text += "       To load project-local config, hooks, and exec policies, add " + folder + " as a trusted project in /home/test/.codex/config.toml.\n"
		}
	}
	return text
}

func warning(text string) []byte {
	b, _ := json.Marshal(object{"method": "configWarning", "params": object{"summary": text, "details": nil}})
	return append(b, '\n')
}

// Codex's warning that it uses no settings of a folder names each, and those that the user has
// already decided about are left out. No other warning is one.
func TestLeftOut(t *testing.T) {
	for _, c := range []struct {
		name, text string
		folders    []string
	}{
		{"one", untrusted("/w"), []string{"/w/.codex"}},
		{"a repository and a folder in it", untrusted("/w x", "/w x/2. sub"), []string{"/w x/.codex", "/w x/2. sub/.codex"}},
		{"a long one", untrusted("/" + strings.Repeat("w", 5000)), []string{"/" + strings.Repeat("w", 5000) + "/.codex"}},
		{"one that's too long", untrusted("/" + strings.Repeat("w", 9000)), []string{"/" + strings.Repeat("w", 9000) + "/.codex"}},
		{"one of them marked", untrusted("!/w", "/w/sub"), []string{"/w/sub/.codex"}},
		{"the other marked", untrusted("/w", "!/w/sub"), []string{"/w/.codex"}},
		{"all marked", untrusted("!/w", "!/w/sub"), nil},
		{"another", "Ignored unsupported project-local config keys in /w/.codex/config.toml: notify.\n    1. /w/.codex\n", nil},
		{"words that aren't known", "Nothing is loaded until the project is trusted.", nil},
		{"none", "", nil},
	} {
		out := decode(t, adapter.Input{Stdout: warning(c.text)})
		if len(out.Faults) != 0 || len(out.Live) != 1 || out.Live[0].Unrecognized != (c.folders == nil) || len(out.Observations) != min(1, len(c.folders)) {
			t.Errorf("%s: %+v", c.name, out)
		}
		for _, o := range out.Observations {
			var n transcript.Notice
			if err := json.Unmarshal(o.Payload, &n); err != nil || o.Kind != "leftOut" || o.End == 0 {
				t.Fatalf("%s: %+v (%v)", c.name, o, err)
			}
			want := strings.TrimSpace(c.text)
			if len(want) > maxWarning {
				want = want[:maxWarning] + "…"
			}
			if n.Code != "left-out" || n.Text != want || !slices.Equal(n.LeftOut.Folders, c.folders) ||
				!slices.Equal(n.LeftOut.Command, []string{"codex"}) || n.LeftOut.Answer != "Trust and continue" {
				t.Errorf("%s: says %+v, %+v", c.name, n, n.LeftOut)
			}
		}
	}
	if out := decode(t, adapter.Input{Stdout: []byte(`{"method":"configWarning","params":{"summary":["until the project is trusted"]}}` + "\n")}); len(out.Observations)+len(out.Faults) != 0 {
		t.Errorf("one of another form: %+v", out)
	}
}

// What Codex says before a conversation begins stands above its first row, in each page that
// goes back to that, and nowhere else.
func TestViewLeftOut(t *testing.T) {
	p := newPage(t)
	meta := `{"type":"session_meta","payload":{"id":"` + thread + `"}}` + "\n"
	p.file(meta, p.says(1))
	p.top = leftOut([]byte(`{"summary":` + string(payload(untrusted("/w"))) + `}`))
	p.read()
	p.is("!left-out | > Again")
	if e := p.entries[0].Events[0]; e.UID == "" || e.UID == p.entries[1].Events[0].UID || len(e.Notice.LeftOut.Folders) != 1 {
		t.Errorf("it is %+v", e)
	}
	p.file(filedMessage("m1", "So."))
	p.item("completed", "m1", "So.")
	p.read()
	p.is("!left-out | > Again | So.")

	p.v.keep = 1
	p.file(filedMessage("m2", "Then."))
	p.read()
	kept, _ := p.v.Since(0)
	if kept.FromStart || says(kept.Entries) != "Then." {
		t.Fatal("keeps", says(kept.Entries))
	}
	for at, want := range map[int]string{3: "!left-out | > Again | So.", 2: "!left-out | > Again", 1: "!left-out"} {
		older, top, err := p.v.Older(t.Context(), kept.Gen, p.entries[at].ID)
		if err != nil || !top || says(older) != want || older[0].ID != p.entries[0].ID {
			t.Errorf("above %d: %s, %v (%v)", at, says(older), top, err)
		}
	}
	if older, top, err := p.v.Older(t.Context(), kept.Gen, p.entries[0].ID); err != nil || !top || len(older) != 0 {
		t.Errorf("above it: %s, %v (%v)", says(older), top, err)
	}

	// A page that doesn't go back to the start has it once the reader does.
	if err := os.WriteFile(p.path, []byte(meta+p.says(2)+strings.Repeat(filedMessage("m", strings.Repeat("x", 4000)), 400)), 0600); err != nil {
		t.Fatal(err)
	}
	p.v, p.entries, p.count = NewView(p.v.home, thread), nil, 0
	p.read()
	u, _ := p.v.Since(0)
	if u.FromStart || strings.Contains(says(u.Entries), "left-out") {
		t.Fatal("a late page has", len(u.Entries), u.FromStart)
	}
	for at, top := u.Entries[0].ID, false; !top; {
		var older []conv.Entry
		var err error
		if older, top, err = p.v.Older(t.Context(), u.Gen, at); err != nil || len(older) == 0 {
			t.Fatal(len(older), err)
		}
		if got := strings.Count(says(older), "!left-out"); got == 1 != top || top && !strings.HasPrefix(says(older), "!left-out | > Again | x") {
			t.Fatalf("%d of them, at the start %v: %.60s", got, top, says(older))
		}
		at = older[0].ID
	}
}
