package boxes

import (
	"encoding/json"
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
		true:  `{"kind":"codex","name":"Codex","agents":true,"places":["host"],"models":true,"asSet":true,"terminal":["codex","resume"]}`,
	} {
		now := was
		now.offered = offered
		if codecs["codex"] = now; told() != want {
			t.Errorf("offered %v, the app is told %s", offered, told())
		}
	}
	for _, h := range Harnesses() {
		if _, ok := codecs[h.Kind]; !ok {
			t.Error("the hub can't read", h.Kind)
		}
	}
	if len(Harnesses()) != len(codecs) {
		t.Error("the app isn't told of every harness")
	}
}
