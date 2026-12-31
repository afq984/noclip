package codex

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

func runs(what, id, command string) string {
	line, _ := json.Marshal("/bin/bash -lc '" + command + "'")
	return fmt.Sprintf(`{"method":"item/%s","params":{"threadId":%q,"turnId":"one","startedAtMs":1767000000000,"item":{"type":"commandExecution","id":%q,"command":%s}}}`+"\n",
		what, thread, id, line)
}

// feed decodes each line by itself, as another hub could that goes on from the saved state. It
// gives the state, how often the background changed, and what the turns that ended say of it.
func feed(t *testing.T, at *adapter.Checkpoint, says string) (s state, changes int, results string) {
	t.Helper()
	for line := range strings.Lines(says) {
		out := decode(t, adapter.Input{Checkpoint: *at, Session: thread, Stdout: []byte(line)})
		*at = adapter.Checkpoint{Stdout: at.Stdout + out.Stdout, Version: out.Version, State: out.State}
		if out.Recounted {
			changes++
		}
		for _, o := range out.Observations {
			var p struct{ Commands int }
			if json.Unmarshal(o.Payload, &p); o.Kind == "result" {
				results += fmt.Sprint(p.Commands)
			} else if p.Commands != 0 {
				t.Error("counted in a", o.Kind)
			}
		}
	}
	if err := json.Unmarshal(at.State, &s); err != nil {
		t.Fatal(err)
	}
	return s, changes, results
}

// A command that its turn didn't end counts from the turn's end until its own.
func TestBackground(t *testing.T) {
	begins, ends, stopped := steerTurn("one", "inProgress"), steerTurn("one", "completed"), steerTurn("one", "interrupted")
	review := `{"id":"review/start:` + id(3) + `","result":{"turn":{"id":"one","status":"inProgress"},"reviewThreadId":"` + thread + `"}}` + "\n" + steerTurn("in", "inProgress")
	compact := `{"id":"thread/compact/start:` + id(3) + `","result":{}}` + "\n" + begins + steerItem(thread, "started", `{"type":"contextCompaction","id":"i"}`)
	a, b := runs("started", "a", "sleep 1"), runs("started", "b", "sleep 2")
	overA, overB := runs("completed", "a", "sleep 1"), runs("completed", "b", "sleep 2")
	const running = `"kind":"command","description":"sleep 1","startedAt":1767000000000}`
	for name, c := range map[string]struct {
		says, want string
		changes    int
		results    string
	}{
		"in its turn":              {begins + a, "", 0, ""},
		"ended in its turn":        {begins + a + overA + ends, "", 0, "0"},
		"the turn ends by itself":  {begins + a + ends, `{"commands":1,"tasks":[{"id":"a",` + running + `]}`, 1, "1"},
		"the turn is interrupted":  {begins + a + stopped, `{"commands":1,"tasks":[{"id":"a",` + running + `]}`, 1, "1"},
		"the turn fails":           {begins + a + steerTurn("one", "failed"), `{"commands":1,"tasks":[{"id":"a",` + running + `]}`, 1, "1"},
		"and then it ends":         {begins + a + stopped + overA, "", 2, "1"},
		"in the next turn":         {begins + a + ends + begins + b + overB, `{"commands":1,"tasks":[{"id":"a",` + running + `]}`, 1, "1"},
		"one of two ends":          {begins + b + a + ends + overB, `{"commands":1,"tasks":[{"id":"a",` + running + `]}`, 2, "2"},
		"told of twice":            {begins + a + a + ends + ends, `{"commands":1,"tasks":[{"id":"a",` + running + `]}`, 1, "11"},
		"ended in a new form":      {begins + a + ends + strings.Replace(overA, `"command":"/bin/bash -lc 'sleep 1'"`, `"command":["sleep","1"]`, 1), "", 2, "1"},
		"not seen to begin":        {begins + ends + overB, "", 0, "0"},
		"a subagent's":             {begins + strings.Replace(a, thread, id(2), 1) + ends, "", 0, "0"},
		"another item":             {begins + strings.Replace(a, "commandExecution", "mcpToolCall", 1) + ends, "", 0, "0"},
		"a review's ends with it":  {review + a + ends, "", 0, "0"},
		"also if it's interrupted": {review + a + stopped, "", 0, "0"},
		"a script's in a compact":  {compact + a + ends, `{"commands":1,"tasks":[{"id":"a",` + running + `]}`, 1, "1"},
		"from before a review":     {begins + a + ends + review + b + ends, `{"commands":1,"tasks":[{"id":"a",` + running + `]}`, 1, "11"},
	} {
		s, changes, results := feed(t, new(adapter.Checkpoint), c.says)
		got := ""
		if s.Background != nil {
			got = string(payload(s.Background))
		}
		if got != c.want || changes != c.changes || results != c.results {
			t.Errorf("%s: %s after %d changes, and the results say %q", name, got, changes, results)
		}
		whole := decode(t, adapter.Input{Session: thread, Stdout: []byte(c.says)})
		var once state
		if json.Unmarshal(whole.State, &once); c.want != "" && string(payload(once.Background)) != c.want || c.want == "" && once.Background != nil {
			t.Errorf("%s: read at once %s", name, payload(once.Background))
		}
	}
}

// All are counted, however many Codex has and however long they are, and the state stays in
// its bounds. Those that are listed stay until they end.
func TestBackgroundBounds(t *testing.T) {
	const most = 64 // Codex ends one before it begins another
	var at adapter.Checkpoint
	said, _ := json.Marshal(strings.Repeat("\x01", 20000))
	says := steerTurn("one", "inProgress") + steerItem(thread, "completed", `{"type":"agentMessage","id":"m","text":`+string(said)+`}`)
	name := func(n int) string { return fmt.Sprintf("exec-00000000-0000-4000-8000-%012d", n) }
	for n := range most {
		says += runs("started", name(n), strings.Repeat("\x01\"", 5000))
	}
	s, _, _ := feed(t, &at, says+runs("started", strings.Repeat("\x01", 5000), "sleep 1"))
	if len(s.Runs) != most {
		t.Error("follows", len(s.Runs))
	}
	out := decode(t, adapter.Input{Checkpoint: at, Session: thread, Stdout: []byte(steerItem(thread, "completed", `{"type":"reasoning"}`)), Stderr: make([]byte, 1<<20)})
	at = adapter.Checkpoint{Stdout: at.Stdout + out.Stdout, Version: out.Version, State: out.State}
	last := steerTurn("one", "completed")
	was := -1
	for n := range most + 1 {
		s, _, _ = feed(t, &at, last)
		if len(at.State) > adapter.MaxState {
			t.Fatal("a state of", len(at.State))
		}
		if n == most {
			break
		}
		b := s.Background
		if b == nil || b.Commands != most-n || len(b.Tasks) == 0 || len(payload(b.Tasks)) > maxTasks || len(b.Tasks) < was-1 {
			t.Fatalf("%d ended: %s", n, payload(b))
		}
		for i, c := range b.Tasks {
			if c.ID != name(n+i) {
				t.Fatalf("%d ended: %s in place %d", n, c.ID, i)
			}
		}
		was, last = len(b.Tasks), runs("completed", name(n), "")
	}
	if s.Background != nil || len(s.Runs) != 0 {
		t.Errorf("left: %s", payload(s))
	}
}
