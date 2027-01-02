package boxes

import (
	"encoding/json"
	"slices"
	"testing"
)

// The app offers what this says, so a harness that isn't offered has nothing but its name.
func TestHarnesses(t *testing.T) {
	told := func() string {
		b, err := json.Marshal(Harnesses()[1])
		check(t, err)
		return string(b)
	}
	was := codecs["codex"]
	t.Cleanup(func() { codecs["codex"] = was })
	for offered, want := range map[bool]string{
		false: `{"kind":"codex","name":"Codex","agents":false}`,
		true:  `{"kind":"codex","name":"Codex","agents":false,"places":["host","box"],"models":true,"rereadsLogin":true,"modelNextTurn":true,"asSet":true,"midTurn":true,"commands":["compact","review"],"bare":["compact"],"alone":["compact","review"],"terminalOnly":["agents","approve","apps","archive","btw","cd","clear","config","copy","daemon","debug-config","delete","diff","exit","experimental","export","fast","feedback","fork","goal","hooks","ide","import","init","keymap","logout","mcp","memories","mention","new","permissions","persistent","personality","pets","plan","plugins","ps","pwd","quit","raw","rc","recap","rename","resume","side","skills","status","statusline","stop","subagents","theme","title","tui","usage","vim","voice","warnings","worktree"],"terminal":["codex","resume"],"folderPrograms":true,"files":true}`,
	} {
		now := was
		now.offered = offered
		if codecs["codex"] = now; told() != want {
			t.Errorf("offered %v, the app is told %s", offered, told())
		}
	}
	// An app from before places offers what has agents as it does Claude Code, and would start
	// that one in its place.
	for _, h := range Harnesses() {
		if h.Agents != (h.Kind == "claude") {
			t.Errorf("an earlier app is told of %s: agents %v", h.Kind, h.Agents)
		}
		if _, ok := codecs[h.Kind]; !ok {
			t.Error("the hub can't read", h.Kind)
		}
	}
	if len(Harnesses()) != len(codecs) {
		t.Error("the app isn't told of every harness")
	}
}

func TestAgyHidden(t *testing.T) {
	hidesAgy(t)
	b, err := json.Marshal(report("agy"))
	check(t, err)
	if string(b) != `{"kind":"agy","name":"Antigravity","agents":false}` {
		t.Fatal(string(b))
	}
}

func TestCodexOffered(t *testing.T) {
	if got := hostHarnesses(); !slices.Contains(got, "codex") {
		t.Errorf("host offers %v, missing Codex", got)
	}
	if !startsIn("host", "codex") || !startsIn("b-1", "codex") {
		t.Error("Codex should start and resume on the host and in a box")
	}
}

func TestHarnessesWireJSON(t *testing.T) {
	got, err := json.Marshal(Harnesses())
	check(t, err)
	const want = `[` +
		`{"kind":"claude","name":"Claude Code","agents":true,"modes":["bypassPermissions"],"places":["host","box"],"models":true,"rereadsLogin":true,"midTurn":true,"commands":["clear","new","reset","compact","model","effort"],"terminal":["claude","--resume"],"folderPrograms":true,"files":true,"continues":true},` +
		`{"kind":"codex","name":"Codex","agents":false,"places":["host","box"],"models":true,"rereadsLogin":true,"modelNextTurn":true,"asSet":true,"midTurn":true,"commands":["compact","review"],"bare":["compact"],"alone":["compact","review"],"terminalOnly":["agents","approve","apps","archive","btw","cd","clear","config","copy","daemon","debug-config","delete","diff","exit","experimental","export","fast","feedback","fork","goal","hooks","ide","import","init","keymap","logout","mcp","memories","mention","new","permissions","persistent","personality","pets","plan","plugins","ps","pwd","quit","raw","rc","recap","rename","resume","side","skills","status","statusline","stop","subagents","theme","title","tui","usage","vim","voice","warnings","worktree"],"terminal":["codex","resume"],"folderPrograms":true,"files":true},` +
		`{"kind":"agy","name":"Antigravity","agents":false,"modes":["fullAccess"],"places":["host","box"],"models":true,"rereadsLogin":false,"modelNextTurn":true,"asSet":true,"midTurn":true,"terminalOnly":["clear","new","reset"],"folderPrograms":true,"files":true}` +
		`]`
	if string(got) != want {
		t.Errorf("Harnesses() JSON =\n%s\nwant:\n%s", got, want)
	}
}
