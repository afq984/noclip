package hub

import (
	"encoding/json"
	"testing"

	"github.com/afq984/noclip/internal/coordapi"
)

func TestCoordinatorProjections(t *testing.T) {
	ask := AskFromCoordinator(&coordapi.Dialog{Hash: "h", Options: []coordapi.Option{{N: "1", Def: true, Pointer: true}}, Walk: true, Enter: true})
	b, _ := json.Marshal(ask)
	var m map[string]json.RawMessage
	json.Unmarshal(b, &m)
	var opts []map[string]any
	json.Unmarshal(m["options"], &opts)
	if opts[0]["def"] != true {
		t.Fatal("isDefault lost")
	}
	if _, ok := m["walk"]; ok {
		t.Fatal("machine navigation leaked")
	}
	if _, ok := opts[0]["pointer"]; ok {
		t.Fatal("pointer leaked")
	}
	f := FrameFromCoordinator(coordapi.CFrame{Styles: []coordapi.Style{{}, {FG: "2", BG: "#aabbcc", Bold: true, Underline: true}}, Lines: [][]coordapi.Run{{{Text: "redacted", Style: 1}}}, Analysis: coordapi.Analysis{Input: coordapi.Input{Found: true}}})
	var styles []map[string]any
	if e := json.Unmarshal(f.Styles, &styles); e != nil {
		t.Fatal(e)
	}
	if styles[1]["fg"] != float64(2) || styles[1]["bg"] != "#aabbcc" || styles[1]["b"] != float64(1) || styles[1]["u"] != float64(1) {
		t.Fatal(string(f.Styles))
	}
	b, _ = json.Marshal(f)
	json.Unmarshal(b, &m)
	if _, ok := m["analysis"]; ok {
		t.Fatal("analysis leaked")
	}
}

func TestAgentTranscriptCapability(t *testing.T) {
	for _, tc := range []struct {
		kind string
		want bool
	}{{"claude", true}, {"codex", true}, {"agy", false}, {"unknown", false}} {
		t.Run(tc.kind, func(t *testing.T) {
			a, err := AgentFromCoordinator("local", coordapi.CAgent{Terminal: "t", Agent: tc.kind, Status: "idle"})
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(a)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				Transcript *bool `json:"transcript"`
				Conv       *Conv `json:"conv"`
			}
			if err := json.Unmarshal(data, &wire); err != nil {
				t.Fatal(err)
			}
			if wire.Conv != nil || wire.Transcript == nil || *wire.Transcript != tc.want {
				t.Fatalf("unexpected fresh agent payload: %s", data)
			}
		})
	}
}

func TestAgentFromCoordinatorRejectsInvalidTerminalIDs(t *testing.T) {
	for _, id := range []string{"", "pane/terminal", "pane:terminal", "pane%2f", ".", "..", "pane tab", "café", "pane\n"} {
		if _, err := AgentFromCoordinator("local", coordapi.CAgent{Terminal: id}); err == nil {
			t.Errorf("accepted terminal ID %q", id)
		}
	}
	if _, err := AgentFromCoordinator("local", coordapi.CAgent{Terminal: "Term_2.a-z"}); err != nil {
		t.Fatal(err)
	}
}

func TestWideningAndFallbackAimsArePreserved(t *testing.T) {
	d := coordapi.Dialog{Parsed: false, Hash: "fallback-stable", Exact: "fallback-exact"}
	a, err := AgentFromCoordinator("local", coordapi.CAgent{Terminal: "t", Status: "blocked", Dialog: &d})
	if err != nil {
		t.Fatal(err)
	}
	f := FrameFromCoordinator(coordapi.CFrame{DialogExact: d.Exact})
	if a.Ask == nil || a.Ask.Exact != d.Exact || f.DialogExact != a.Ask.Exact {
		t.Fatal("fallback keypad exact aim lost", a, f)
	}
	for _, label := range []string{"Yes, allow all edits during this session (shift+tab)", "Yes, allow reading from Downloads/ during this session", "Yes, and auto-accept edits", "Yes, and bypass permissions"} {
		ask := AskFromCoordinator(&coordapi.Dialog{Parsed: true, Options: []coordapi.Option{{N: "2", Label: label, Role: "approve_always"}}})
		if ask.Options[0].Role != "approve_always" {
			t.Fatal("widening approval lost two-step role", ask.Options[0])
		}
	}
}
