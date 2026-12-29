package codex

import (
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

func TestActivityOf(t *testing.T) {
	begins := func(item string) adapter.Live {
		return adapter.Live{Type: "item/started", Frame: []byte(`{"method":"item/started","params":{"item":{"id":"i",` + item + `}}}`)}
	}
	for want, l := range map[string]adapter.Live{
		"make test":                begins(`"type":"commandExecution","command":"/usr/bin/zsh -lc 'make test'","commandActions":[{"type":"unknown","command":"make test"}]`),
		"make -j2":                 begins(`"type":"commandExecution","command":"make -j2"`),
		"Read docs/a.md":           begins(`"type":"commandExecution","command":"bash -lc 'cat docs/a.md'","commandActions":[{"type":"read","path":"/w/docs/a.md"}]`),
		"cat a | wc":               begins(`"type":"commandExecution","command":"bash -lc 'cat a | wc'","commandActions":[{"type":"read","path":"/w/a"},{"type":"unknown"}]`),
		"Edit a.go":                begins(`"type":"fileChange","changes":[{"path":"/w/a.go","kind":{"type":"update"}},{"path":"/w/b.go"}]`),
		"Web search bazel cache":   begins(`"type":"webSearch","query":"bazel cache"`),
		"Image /tmp/a.png":         begins(`"type":"imageView","path":"/tmp/a.png"`),
		"Wait":                     begins(`"type":"sleep","durationMs":5`),
		"Agent Look at the tests.": begins(`"type":"collabAgentToolCall","tool":"spawnAgent","prompt":"Look at\nthe tests."`),
		"ask":                      begins(`"type":"mcpToolCall","server":"srv","tool":"ask"`),
	} {
		if got := ActivityOf(l, "/w"); got != (adapter.Activity{Step: want}) {
			t.Errorf("%q, want %q", got.Step, want)
		}
	}
	for _, l := range []adapter.Live{begins(`"type":"reasoning"`), begins(`"type":"agentMessage","text":""`), begins(`"type":"collabAgentToolCall","tool":"wait"`),
		{Type: "item/completed", Frame: begins(`"type":"sleep"`).Frame}, {Type: "item/started", Frame: []byte("{")}} {
		if got := ActivityOf(l, "/w"); got != (adapter.Activity{}) {
			t.Error(string(l.Frame), "gives", got)
		}
	}
	if got := ActivityOf(adapter.Live{Type: "turn/completed"}, "/w"); got != (adapter.Activity{Done: true}) {
		t.Error("the end gives", got)
	}
}

func TestScript(t *testing.T) {
	for command, want := range map[string]string{
		`/bin/bash -lc 'make test'`:     `make test`,
		`bash -c ls`:                    `ls`,
		`sh -lc "echo \"it's \$5\" \n"`: `echo "it's $5" \n`,
		`bash -lc 'a='"'"'b c'"'"`:      `a='b c'`,
		`bash -lc a\ b`:                 `a b`,
		`bash -lc ls -l`:                `bash -lc ls -l`,
		`make -c 'x'`:                   `make -c 'x'`,
		`git -c user.name=x commit`:     `git -c user.name=x commit`,
		`env A=1 bash -lc 'ls'`:         `env A=1 bash -lc 'ls'`,
		"bash -lc 'cat <<E\nit is\nE'":  "cat <<E\nit is\nE",
		`bash -lc 'ls`:                  `bash -lc 'ls`,
	} {
		if got := script(command); got != want {
			t.Errorf("%s gives %q, want %q", command, got, want)
		}
	}
}
