package claude

import (
	"encoding/json"
	"strings"
	"testing"
)

func named(c SlashCommand, name string) bool { return c.Name == name }

// An entry of the list has what a menu shows, and no more of it than one line.
func TestReadCommand(t *testing.T) {
	long := strings.Repeat("w", 300)
	for entry, want := range map[string]string{
		`{"name":"compact","description":"Free up context","argumentHint":"<how>","builtin":true}`: `{"name":"compact","hint":"<how>","description":"Free up context"}`,
		`{"name":"clear","aliases":["reset","new"],"builtin":true}`:                                `{"name":"clear","aliases":["reset","new"]}`,
		// Whose it is stands apart. Without the ending on its own, as before 2.1.358, it stays in the text.
		`{"name":"ship","description":"Ship it (user)","descriptionEnding":" (user)","source":"user"}`:       `{"name":"ship","description":"Ship it","own":true}`,
		`{"name":"ship","description":"Ship it (user)"}`:                                                     `{"name":"ship","description":"Ship it (user)","own":true}`,
		`{"name":"api","description":"Read this first. Always.","menuDescription":"The API","builtin":true}`: `{"name":"api","description":"The API"}`,
		`{"name":"tidy","description":"\n Tidies.\nUse it when …","builtin":true}`:                           `{"name":"tidy","description":"Tidies."}`,
		`{"name":"long","description":"` + long + `","argumentHint":"` + long + `","builtin":true}`:          `{"name":"long","hint":"` + long[:128] + `","description":"` + long[:200] + `"}`,
		`{"name":"many","aliases":["","1",7,"` + long + `","2","3","4","5","6","7","8","9"],"builtin":true}`: `{"name":"many","aliases":["1","2","3","4","5","6","7","8"]}`,
		`{"name":"odd","description":7,"argumentHint":{},"aliases":"x","builtin":"true"}`:                    `{"name":"odd","own":true}`,
		// What an MCP server, a plugin or a project says is only words on a line.
		`{"name":"srv:greet (MCP)","description":"Greets\u001b[31m\tthem\u202e","argumentHint":"a\nb"}`: `{"name":"srv:greet (MCP)","hint":"a","description":"Greets[31m them","own":true}`,
		`{"name":"bad","aliases":["a\nb","\u001b","\u202eb","ok"],"builtin":true}`:                      `{"name":"bad","aliases":["ok"]}`,
		`{"name":"a\nb"}`: `null`,
	} {
		var f fields
		if err := json.Unmarshal([]byte(entry), &f); err != nil {
			t.Fatal(entry, err)
		}
		if got, _ := json.Marshal(readCommand(f)); string(got) != strings.ReplaceAll(want, "<how>", `\u003chow\u003e`) {
			t.Errorf("%.100s:\n got %s\nwant %s", entry, got, want)
		}
	}
}

// Claude Code tells the whole list anew when it changes, also between turns.
func TestCommandsChanged(t *testing.T) {
	many := strings.Repeat(`{"name":"many","description":"`+strings.Repeat("<", 200)+`"},`, 200)
	out, _ := Decode(Input{Session: session, Stdout: frames(
		`{"type":"system","subtype":"commands_changed","commands":[{"name":"new","description":"Fresh"},{"name":"clear","builtin":true},{}]}`,
		`{"type":"system","subtype":"commands_changed","commands":7}`,
		`{"type":"system","subtype":"commands_changed"}`,
		`{"type":"system","subtype":"commands_changed","commands":[`+many+`{"name":"last"}]}`,
		`{"type":"system","subtype":"commands_changed","commands":[]}`)})
	got := kinds(out.Observations, "commands")
	if len(got) != 3 || string(got[0].Payload) != `{"commands":[{"name":"new","description":"Fresh","own":true},{"name":"clear"}],"commandsOmitted":1}` ||
		string(got[2].Payload) != `{"commands":[]}` {
		t.Fatalf("%.500s", got)
	}
	var p struct {
		Commands        []SlashCommand
		CommandsOmitted int
	}
	if json.Unmarshal(got[1].Payload, &p); len(p.Commands) < 40 || len(p.Commands)+p.CommandsOmitted != 201 {
		t.Errorf("of 201 commands %d kept, %d omitted", len(p.Commands), p.CommandsOmitted)
	}
}

// An earlier hub saved the names alone.
func TestCommandNames(t *testing.T) {
	var got []SlashCommand
	err := json.Unmarshal([]byte(`["compact",{"name":"ship","hint":"[where]","description":"Ship it","aliases":["go"],"own":true}]`), &got)
	if s, _ := json.Marshal(got); err != nil || string(s) != `[{"name":"compact"},{"name":"ship","hint":"[where]","description":"Ship it","aliases":["go"],"own":true}]` {
		t.Errorf("%s %v", s, err)
	}
}
