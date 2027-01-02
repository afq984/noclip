package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

const thread = "10000000-0000-4000-8000-000000000001"

func id(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

func decode(t *testing.T, in adapter.Input) adapter.Output {
	t.Helper()
	out, err := DecodeRead(in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestStdio(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), "cmd/noclip/testdata/codex-stdio.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var sent bytes.Buffer
	line := func(l adapter.Line, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		sent.Write(l.Bytes)
	}
	start := Start{Folder: "/home/test/project", Instructions: "Fixture instructions."}
	line(InitializeLine(id(1)))
	line(ThreadLine(id(2), start))
	line(PromptLine(id(3), thread, "First", nil, "", ""))
	line(PromptLine(id(4), thread, "Second", nil, "", ""))
	line(InterruptLine(id(5), thread, "10000000-0000-4000-8000-000000000004"))
	start.Thread = thread
	line(InitializeLine(id(1)))
	line(ThreadLine(id(2), start))
	line(PromptLine(id(6), thread, "Third", nil, "", ""))
	line(RefuseLine(id(7), "0", "item/commandExecution/requestApproval"))
	var requests, first, second bytes.Buffer
	stdout := &first
	for _, l := range strings.SplitAfter(string(data), "\n") {
		if strings.HasPrefix(l, "> ") {
			if first.Len() != 0 && strings.Contains(l, `"method":"initialize"`) {
				stdout = &second
			}
			requests.WriteString(l[2:])
		} else if strings.HasPrefix(l, "< ") {
			stdout.WriteString(l[2:])
		}
	}
	if !bytes.Equal(sent.Bytes(), requests.Bytes()) {
		t.Errorf("client writes differ:\n%s", sent.String())
	}
	for _, c := range []struct {
		session                string
		raw                    []byte
		want                   string
		items, deltas, retries int
	}{
		{"", first.Bytes(), "control session control receipt turn result receipt turn control result", 9, 2, 1},
		{thread, second.Bytes(), "control session control receipt turn permission withdrawn result", 6, 1, 0},
	} {
		out := decode(t, adapter.Input{Session: c.session, Stdout: c.raw})
		var kinds []string
		for i, o := range out.Observations {
			kinds = append(kinds, o.Kind)
			if o.Kind == "session" && (o.Correlation != thread || out.Observations[i+1].Ordinal != 1 || out.Observations[i+1].End != o.End) {
				t.Fatal(o)
			}
			if (o.Kind == "permission" || o.Kind == "withdrawn") && o.Question != "0" {
				t.Fatal(o)
			}
			if o.Kind == "result" {
				want := "completed"
				if o.Turn == "10000000-0000-4000-8000-000000000004" {
					want = "interrupted"
				}
				if !strings.Contains(string(o.Payload), `"status":"`+want+`"`) {
					t.Fatal(o)
				}
			}
			if o.Kind == "receipt" && (o.Correlation == "" || o.Turn != out.Observations[i+1].Turn) {
				t.Fatal(o)
			}
		}
		if got := strings.Join(kinds, " "); got != c.want {
			t.Fatalf("got %s, want %s", got, c.want)
		}
		for _, v := range out.Live {
			if v.Unrecognized || !bytes.HasSuffix(c.raw[:v.End], v.Frame) || bytes.Contains(v.Frame, []byte(TurnEnd)) != (v.Type == "turn/completed") {
				t.Fatal(v)
			}
			switch v.Type {
			case "item/started", "item/completed":
				c.items--
			case "item/agentMessage/delta":
				c.deltas--
			case "error":
				if bytes.Contains(v.Frame, []byte(`"willRetry":true`)) {
					c.retries--
				}
			}
		}
		if c.items != 0 || c.deltas != 0 || c.retries != 0 {
			t.Error("missing or extra live events", c.items, c.deltas, c.retries)
		}
		// Read a byte at a time, restarting the decoder at every boundary.
		var cp adapter.Checkpoint
		var obs []adapter.Observation
		var live []adapter.Live
		for n := range c.raw {
			x := decode(t, adapter.Input{Checkpoint: cp, Session: c.session, Stdout: c.raw[cp.Stdout : n+1]})
			cp.Stdout += x.Stdout
			cp.State, cp.Version = x.State, x.Version
			obs = append(obs, x.Observations...)
			live = append(live, x.Live...)
		}
		if cp.Stdout != int64(len(c.raw)) || !bytes.Equal(cp.State, out.State) || !reflect.DeepEqual(obs, out.Observations) || !reflect.DeepEqual(live, out.Live) {
			t.Fatal("split reads changed the decode")
		}
	}
}

func TestServerRequests(t *testing.T) {
	for _, q := range []string{`5`, `"5"`, `9007199254740993`, `"initialize:` + id(1) + `"`, `"a\nb"`} {
		input := `{"method":"future","params":{"turnId":"t"},"id":` + q + "}\n" + `{"method":"serverRequest/resolved","params":{"requestId":` + q + "}}\n"
		out := decode(t, adapter.Input{Stdout: []byte(input)})
		a, b := out.Observations[0], out.Observations[1]
		if a.Kind != "permission" || a.Question != q || a.Turn != "t" || b.Kind != "withdrawn" || b.Question != q || !out.Live[0].Unrecognized {
			t.Fatal(a, b)
		}
		l, err := RefuseLine(id(7), a.Question, "future")
		if err != nil || l.ID != id(7) || string(l.Bytes) != `{"error":{"code":-32601,"message":"Unsupported request"},"id":`+q+"}\n" {
			t.Fatal(l, err)
		}
	}
	for _, bad := range []string{"", "null", " null ", "false", "{}", "1.5", `1,"result":{}`} {
		if _, err := RefuseLine(id(7), bad, "future"); err == nil {
			t.Errorf("accepted request id %q", bad)
		}
	}
}

func TestFaultsAndReplies(t *testing.T) {
	input := "bad\n" + `{"id":"turn/start:` + id(1) + `","error":{"code":-32600,"message":"` + strings.Repeat("世", 2000) + `"}}` + "\n" + `{"method":"future","params":[]}` + "\ncut"
	out := decode(t, adapter.Input{Stdout: []byte(input), StdoutEOF: true, Stderr: bytes.Repeat([]byte("a"), 5000)})
	if len(out.Live) != 1 || !out.Live[0].Unrecognized || len(out.Observations) != 3 || len(Stderr(out.State)) != 4096 {
		t.Fatal(out)
	}
	for i, code := range map[int]string{0: "malformed", 2: "truncated"} {
		if got, ok := Suspends(out.Observations[i]); !ok || got != code {
			t.Fatal(i, got)
		}
	}
	o := out.Observations[1]
	var p struct {
		Code             int
		Message, Subtype string
	}
	if json.Unmarshal(o.Payload, &p) != nil || o.Kind != "declined" || o.Correlation != id(1) || p.Subtype != "error" || p.Code != -32600 || len(p.Message) != 4095 || !utf8.ValidString(p.Message) {
		t.Fatal(o)
	}
}

// Only Codex's own answer to a Resume says that another Codex has the thread.
func TestUnready(t *testing.T) {
	refused := func(method, words string) string {
		return `{"id":"` + method + `:` + id(1) + `","error":{"code":-32600,"message":"` + words + `"}}` + "\n"
	}
	open := "thread " + thread + " already has an active writer"
	for _, c := range []struct {
		name, out, err string
		known          bool
	}{
		{"open elsewhere", refused("thread/resume", open), "", true},
		{"open elsewhere, and its log", refused("thread/resume", open), "ERROR " + open + "\n", true},
		{"another error", refused("thread/resume", "no rollout found for thread id "+thread), "", false},
		{"another error, with the words in its log", refused("thread/resume", "no such thread"), open + "\n", false},
		{"a new thread", refused("thread/start", open), "", false},
		{"a turn", refused("turn/start", open), "", false},
		{"nothing", "", "", false},
	} {
		saved := decode(t, adapter.Input{Session: thread, Stdout: []byte(c.out), Stderr: []byte(c.err)}).State
		if why := Unready(saved); (why != "") != c.known {
			t.Errorf("%s: %q", c.name, why)
		}
	}
}

func TestResumeMismatchAndForeignTurns(t *testing.T) {
	other := id(2)
	input := `{"id":"thread/resume:` + id(1) + `","result":{"thread":{"id":"` + other + `"}}}
{"method":"turn/started","params":{"threadId":"` + other + `","turn":{"id":"foreign"}}}
{"method":"item/started","params":{"threadId":"` + other + `"}}
{"method":"turn/completed","params":{"threadId":"` + other + `","turn":{"id":"foreign","status":"completed"}}}
{"method":"turn/completed","params":{"threadId":"` + thread + `","turn":{"id":"own","status":"failed","error":{"message":"failed turn"}}}}
`
	out := decode(t, adapter.Input{Session: thread, Stdout: []byte(input)})
	if len(out.Observations) != 3 || out.Observations[0].Correlation != other || len(out.Live) != 1 {
		t.Fatal(out)
	}
	o := out.Observations[2]
	if o.Kind != "result" || o.Turn != "own" || string(o.Payload) != `{"error":"failed turn","status":"failed"}` {
		t.Fatal(o)
	}
}

// A turn says that the login was rejected only where Codex says so of the login itself.
func TestLoginRejected(t *testing.T) {
	for end, want := range map[string]bool{
		`"failed","error":{"message":"m","codexErrorInfo":"unauthorized"}`:                                  true,
		`"failed","error":{"message":"m","codexErrorInfo":"usageLimitExceeded"}`:                            false,
		`"failed","error":{"message":"m","codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":401}}}`: false,
		`"failed","error":{"message":"m","codexErrorInfo":{"unauthorized":{}}}`:                             false,
		`"interrupted","error":{"message":"m","codexErrorInfo":"unauthorized"}`:                             false,
		`"completed"`: false,
	} {
		out := decode(t, adapter.Input{Session: thread, Stdout: []byte(
			`{"method":"turn/completed","params":{"threadId":"` + thread + `","turn":{"id":"own","status":` + end + "}}}\n")})
		if o := out.Observations[0]; o.Kind != "result" || strings.Contains(string(o.Payload), `"reason":"login_rejected"`) != want {
			t.Errorf("%s: %s", end, o.Payload)
		}
	}
}

func TestBounds(t *testing.T) {
	for _, c := range []adapter.Checkpoint{{Version: 2, State: []byte("{}")}, {Version: 1, State: []byte("null")}, {Version: 1, State: []byte("{")}} {
		out := decode(t, adapter.Input{Checkpoint: c, Stdout: []byte("bad\n")})
		if out.Stdout != 0 || len(out.Faults) != 1 || out.Faults[0].Code != "state" {
			t.Error(out)
		}
	}
	out := decode(t, adapter.Input{Stdout: make([]byte, adapter.MaxLine)})
	if out.Stdout != 0 || len(out.Faults) != 1 || out.Faults[0].Code != "oversized" {
		t.Fatal(out)
	}
}

func TestCommandAndLines(t *testing.T) {
	s := Start{Folder: "/work", Programs: "/run/programs"}
	cmd, err := Command("/home/test", s)
	if err != nil || cmd.Dir != "/work" || strings.Join(cmd.Args, " ") != "/home/test/.local/bin/codex app-server --stdio" || !strings.Contains(strings.Join(cmd.Env, " "), "HOME=/home/test") {
		t.Fatal(cmd, err)
	}
	if !strings.Contains(strings.Join(cmd.Env, " "), "PATH=/run/programs:/usr/local/bin:/usr/bin:/bin") {
		t.Fatal(cmd.Env)
	}
	bad := s
	bad.Programs = "/run/bin:/tmp"
	if _, err := Command("/home/test", bad); err == nil {
		t.Fatal("accepted PATH list")
	}
	if _, err := Command("relative", s); err == nil {
		t.Fatal("relative home")
	}
	bad = s
	bad.FullAccess, bad.Project = true, "../project" // what a box says of its folder can be anything
	if _, err := Command("/home/test", bad); err == nil {
		t.Fatal("relative project")
	}
	s.Thread = "invalid"
	if _, err := ThreadLine(id(1), s); err == nil {
		t.Fatal("bad resume turned into a new start")
	}
	if _, err := InitializeLine("bad"); err == nil {
		t.Fatal("bad id")
	}
	if _, err := InterruptLine(id(1), thread, ""); err == nil {
		t.Fatal("missing turn")
	}
	if _, err := PromptLine(id(1), thread, "\xff", nil, "", ""); err == nil {
		t.Fatal("invalid UTF-8")
	}
	text := "line one\n\"line two\" & <三>"
	line, err := PromptLine(id(1), thread, text, nil, "", "")
	var msg struct {
		Params struct{ Input []struct{ Text string } }
	}
	if err != nil || line.ID != id(1) || bytes.Count(line.Bytes, []byte("\n")) != 1 || json.Unmarshal(line.Bytes, &msg) != nil || msg.Params.Input[0].Text != text {
		t.Fatal(line, err)
	}
}

func TestMalformedRepliesNeverAcknowledge(t *testing.T) {
	for _, raw := range []string{
		`null`,
		`{"id":"future:bad","result":{}}`,
		`{"id":":` + id(1) + `","result":{}}`,
		`{"id":"thread/start:` + id(1) + `","result":{}}`,
		`{"id":"turn/start:` + id(1) + `","result":{"turn":{}}}`,
		`{"id":"turn/interrupt:` + id(1) + `","error":{"message":"no code"}}`,
		`{"id":"initialize:` + id(1) + `","result":{},"error":{"code":1}}`,
		`{"method":"turn/completed","params":{"threadId":"` + thread + `","turn":{"id":"t","status":"inProgress"}}}`,
	} {
		out := decode(t, adapter.Input{Session: thread, Stdout: []byte(raw + "\n")})
		if len(out.Observations) != 1 || out.Observations[0].Kind != "fault" {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestTurnBeforeReceipt(t *testing.T) {
	raw := `{"method":"turn/started","params":{"threadId":"` + thread + `","turn":{"id":"t","status":"inProgress"}}}
{"id":"turn/start:` + id(1) + `","result":{"turn":{"id":"t"}}}
{"id":"turn/interrupt:` + id(2) + `","error":{"code":-32600,"message":"stale"}}
`
	out := decode(t, adapter.Input{Session: thread, Stdout: []byte(raw)})
	obs := out.Observations
	if len(obs) != 3 || obs[0].Kind != "turn" || obs[1].Kind != "receipt" || obs[1].Turn != "t" || obs[1].Correlation != id(1) || obs[2].Kind != "control" || obs[2].Correlation != id(2) || string(obs[2].Payload) != `{"code":-32600,"message":"stale","subtype":"error"}` {
		t.Fatal(out)
	}
}

func TestFutureReplies(t *testing.T) {
	for _, tc := range []struct{ reply, subtype string }{
		{`"result":{}`, "success"},
		{`"result":[1,2]`, "success"},
		{`"result":{"turn":true}`, "success"},
		{`"error":{"code":-1,"message":"no"}`, "error"},
	} {
		raw := `{"id":"model/list:` + id(1) + `",` + tc.reply + "}\n"
		out := decode(t, adapter.Input{Stdout: []byte(raw)})
		if len(out.Observations) != 1 {
			t.Fatal(out)
		}
		o := out.Observations[0]
		if o.Kind != "control" || o.Correlation != id(1) || !bytes.Contains(o.Payload, []byte(`"subtype":"`+tc.subtype+`"`)) {
			t.Error(tc.reply, o.Kind)
		}
	}
}

func TestWireBounds(t *testing.T) {
	limit := strings.Repeat("x", 256)
	long := limit + "z"
	decodeLine := func(raw string) adapter.Output {
		return decode(t, adapter.Input{Session: thread, Stdout: []byte(raw + "\n")})
	}
	for _, raw := range []string{
		`{"id":"` + long + `","method":"ask"}`,
		`{"id":` + strings.Repeat("9", 257) + `,"method":"ask"}`,
		`{"method":"serverRequest/resolved","params":{"requestId":"` + long + `"}}`,
		`{"method":"turn/diff/updated","params":{"threadId":"` + thread + `","turnId":"` + long + `"}}`,
		`{"method":"turn/started","params":{"threadId":"` + thread + `","turn":{"id":"` + long + `"}}}`,
		`{"method":"turn/completed","params":{"threadId":"` + thread + `","turn":{"id":"` + long + `","status":"completed"}}}`,
		`{"id":"turn/start:` + id(1) + `","result":{"turn":{"id":"` + long + `"}}}`,
	} {
		out := decodeLine(raw)
		if len(out.Observations) != 1 || out.Observations[0].Kind != "fault" || len(out.Live) != 0 {
			t.Errorf("accepted %.45s", raw)
		}
	}
	if _, err := RefuseLine(id(1), `"`+long+`"`, "ask"); err == nil {
		t.Error("oversize refusal")
	}
	if _, err := InterruptLine(id(1), thread, long); err == nil {
		t.Error("oversize interrupt")
	}
	method := strings.Repeat("界", 2000)
	out := decodeLine(`{"id":"` + limit + `","method":"` + method + `","params":{"turnId":"` + long + `"}}`)
	o := out.Observations[0]
	if o.Kind != "permission" || o.Turn != "" || o.Question != `"`+limit+`"` {
		t.Error("lost request or retained long turn")
	}
	if len(out.Live) != 1 || len(out.Live[0].Type) > 4096 || !utf8.ValidString(out.Live[0].Type) {
		t.Error("unbounded live type")
	}
	if _, err := RefuseLine(id(1), o.Question, method); err != nil {
		t.Error(err)
	}
}

func TestForeignNotifications(t *testing.T) {
	raw := `{"method":"item/reasoning/textDelta","params":{"threadId":"other"}}
{"method":"thread/status/changed","params":{"threadId":"other"}}
{"method":"future","params":{"threadId":"other"}}
{"method":"ask","id":0,"params":{"threadId":"other"}}
{"method":"serverRequest/resolved","params":{"threadId":"other","requestId":0}}
{"method":"future","params":{"threadId":"` + thread + `"}}
{"method":"global"}
`
	out := decode(t, adapter.Input{Session: thread, Stdout: []byte(raw)})
	if len(out.Observations) != 2 || out.Observations[0].Kind != "permission" || out.Observations[1].Kind != "withdrawn" {
		t.Fatal("lost refusal or withdrawal")
	}
	if len(out.Live) != 2 || out.Live[0].Type != "future" || out.Live[1].Type != "global" {
		t.Errorf("got %d live frames", len(out.Live))
	}
}

// A turn's result gives its last message, though Codex says that before it, and however
// the reads were cut. No turn gets another's.
func TestLastMessage(t *testing.T) {
	item := func(in, kind, text string) string {
		b, _ := json.Marshal(object{"method": "item/completed", "params": object{"threadId": in, "turnId": "t", "item": object{"type": kind, "text": text}}})
		return string(b) + "\n"
	}
	turn := func(method string) string {
		return `{"method":"turn/` + method + `","params":{"threadId":"` + thread + `","turn":{"id":"t","status":"completed"}}}` + "\n"
	}
	long, worst := strings.Repeat("世", 10000), strings.Repeat("\x01", 20000)
	for name, c := range map[string]struct {
		input, want string
		bytes       int
	}{
		"last":    {item(thread, "agentMessage", "first") + item(thread, "agentMessage", "last"), "last", 4},
		"other":   {item(thread, "agentMessage", "it") + item(thread, "reasoning", "no") + item(id(2), "agentMessage", "no") + item(thread, "agentMessage", " \n"), "it", 2},
		"none":    {item(thread, "commandExecution", "no"), "", 0},
		"earlier": {item(thread, "agentMessage", "before it") + turn("started"), "", 0},
		"ended":   {item(thread, "agentMessage", "before it") + turn("completed"), "", 0},
		"long":    {item(thread, "agentMessage", long), long[:16383], 30000},
		"worst":   {item(thread, "agentMessage", worst), worst[:16384], 20000},
	} {
		at := adapter.Checkpoint{Version: 1, State: []byte(`{"Thread":"` + thread + `","Tail":null}`)} // as saved before there was Said
		var said adapter.Said
		for line := range strings.Lines(turn("started") + c.input + turn("completed")) {
			out := decode(t, adapter.Input{Checkpoint: at, Stdout: []byte(line)})
			if len(out.State) > adapter.MaxState {
				t.Error(name, "makes too long a state", len(out.State))
			}
			at.Stdout, at.State = at.Stdout+out.Stdout, out.State
			said = out.Said[at.Stdout]
		}
		if said.Text != c.want || said.Bytes != c.bytes {
			t.Errorf("%s: said %.40v", name, said)
		}
	}
}

// The latest count of the agent's own thread stands, if it has both numbers.
func TestContext(t *testing.T) {
	counts := func(in, usage string) string {
		return `{"method":"thread/tokenUsage/updated","params":{"threadId":"` + in + `","turnId":"t","tokenUsage":` + usage + `}}` + "\n"
	}
	first := counts(thread, `{"total":{"totalTokens":90000},"last":{"totalTokens":30000,"inputTokens":29000},"modelContextWindow":258400}`)
	for name, c := range map[string]struct{ says, want string }{
		"first":       {first, "30000/258400"},
		"next":        {first + counts(thread, `{"last":{"totalTokens":5631},"modelContextWindow":475000}`), "5631/475000"},
		"a subagent":  {first + counts(id(2), `{"last":{"totalTokens":5631},"modelContextWindow":475000}`), "30000/258400"},
		"no window":   {first + counts(thread, `{"last":{"totalTokens":5631},"modelContextWindow":null}`), "0/0"},
		"no tokens":   {first + counts(thread, `{"last":{"totalTokens":0},"modelContextWindow":258400}`), "0/0"},
		"damaged":     {first + counts(thread, `{"last":7,"modelContextWindow":258400}`), "0/0"},
		"turn's end":  {first + `{"method":"turn/completed","params":{"threadId":"` + thread + `","turn":{"id":"t","status":"completed"}}}` + "\n", "30000/258400"},
		"not counted": {`{"method":"turn/started","params":{"threadId":"` + thread + `","turn":{"id":"t"}}}` + "\n", "0/0"},
	} {
		at := adapter.Checkpoint{Version: 1, State: []byte(`{"Thread":"` + thread + `","Tail":null}`)}
		var saved state
		var place int64
		for line := range strings.Lines(c.says) {
			out := decode(t, adapter.Input{Checkpoint: at, Stdout: []byte(line)})
			at.Stdout, at.State, saved = at.Stdout+out.Stdout, out.State, state{}
			if err := json.Unmarshal(at.State, &saved); err != nil {
				t.Fatal(err)
			}
			if own := strings.Contains(line, "tokenUsage") && strings.Contains(line, thread); out.Recounted != own {
				t.Errorf("%s: news is %v after %s", name, out.Recounted, line)
			} else if own && saved.Context.Used > 0 {
				place = at.Stdout
			}
		}
		if got := fmt.Sprintf("%d/%d", saved.Context.Used, saved.Context.Limit); got != c.want || saved.Context.Used > 0 && saved.Context.At != place {
			t.Errorf("%s: %s at %d, want %s at %d", name, got, saved.Context.At, c.want, place)
		}
	}
}

// A start says what its thread uses, and a prompt can name what the thread is to use from then on.
func TestThreadUses(t *testing.T) {
	for said, want := range map[string]string{
		``:                                       `{}`,
		`,"model":"big","reasoningEffort":"low"`: `{"effort":"low","model":"big"}`,
		`,"model":"big","reasoningEffort":null`:  `{"model":"big"}`,
		`,"model":{"name":"big"},"reasoningEffort":["low"]`:      `{}`,
		`,"model":"b\u0000","reasoningEffort":"` + thread + `"`:  `{"effort":"` + thread + `"}`,
		`,"model":"` + strings.Repeat("m", 129) + `","effort":1`: `{}`,
	} {
		out := decode(t, adapter.Input{Harness: "codex", Stdout: []byte(`{"id":"thread/resume:` + id(1) + `","result":{"thread":{"id":"` + thread + `"}` + said + "}}\n")})
		if o := out.Observations; len(o) != 2 || o[0].Kind != "session" || string(o[0].Payload) != want || o[1].Kind != "control" {
			t.Errorf("%.60s: %+v", said, out)
		}
	}
	for want, use := range map[string][2]string{`{}`: {}, `{"model":"big"}`: {"big", ""}, `{"effort":"low","model":"big"}`: {"big", "low"}} {
		line, err := PromptLine(id(1), thread, "x", nil, use[0], use[1])
		var said struct {
			Method string
			Params map[string]any
		}
		if err != nil || json.Unmarshal(line.Bytes, &said) != nil || said.Method != "turn/start" || said.Params["threadId"] != thread {
			t.Fatal(line, err)
		}
		for _, name := range []string{"threadId", "clientUserMessageId", "input"} {
			delete(said.Params, name)
		}
		if got, _ := json.Marshal(said.Params); string(got) != want {
			t.Errorf("names %s, want %s", got, want)
		}
	}
}

func TestModels(t *testing.T) {
	line, err := ModelsLine(id(1))
	if want := `{"id":"model/list:` + id(1) + `","method":"model/list","params":{}}` + "\n"; err != nil || string(line.Bytes) != want {
		t.Errorf("asks %s (%v), want %s", line.Bytes, err, want)
	}
	long := strings.Repeat("長", 200)
	for said, want := range map[string]string{
		`"result":{"data":[{"model":"a","displayName":"A 1","description":"Good","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":""}],"defaultReasoningEffort":"low"},
			{"model":"b","hidden":true},{"model":""},{"model":"c\n"},{"model":"default"},{"model":"d","defaultReasoningEffort":"high","displayName":"` + long + `","description":"` + long + `"}]}`: `models {"models":[{"value":"a","name":"A 1","description":"Good","efforts":["low"],"usual":"low"},{"value":"d","name":"` +
			long[:63] + `","description":"` + long[:255] + `"}]}`,
		`"result":{"data":[]}`:                   `control {"subtype":"success"}`,
		`"result":{"data":{}}`:                   `control {"subtype":"success"}`,
		`"result":[]`:                            `control {"subtype":"success"}`,
		`"error":{"code":-32603,"message":"no"}`: `control {"code":-32603,"message":"no","subtype":"error"}`,
	} {
		out := decode(t, adapter.Input{Harness: "codex", Stdout: []byte(`{"id":"model/list:` + id(1) + `",` + strings.NewReplacer("\n", "", "\t", "", "c\\n", `c\n`).Replace(said) + "}\n")})
		if len(out.Observations) != 1 || out.Observations[0].Correlation != id(1) {
			t.Fatalf("%s: %+v", said, out)
		}
		if o := out.Observations[0]; o.Kind+" "+string(o.Payload) != want {
			t.Errorf("%.80s: %s %s, want %s", said, o.Kind, o.Payload, want)
		}
	}
	many := decode(t, adapter.Input{Harness: "codex", Stdout: []byte(`{"id":"model/list:` + id(1) + `","result":{"data":[` +
		strings.TrimSuffix(strings.Repeat(`{"model":"m"},`, 200), ",") + "]}}\n")})
	if n := bytes.Count(many.Observations[0].Payload, []byte(`"value"`)); n != adapter.MaxModels {
		t.Error("keeps", n)
	}
}

func TestOptionalFields(t *testing.T) {
	for raw, want := range map[string]string{
		`{"method":"future","params":{},"result":null}`:                                                                 "",
		`{"method":"future","id":null}`:                                                                                 "",
		`{"id":"initialize:` + id(1) + `","result":null,"error":{"code":-1,"message":"x"}}`:                             "control",
		`{"id":null,"error":{"code":-32700,"message":"x"}}`:                                                             "unmatched_reply",
		`{"id":"turn/interrupt:` + id(1) + `","result":null}`:                                                           "unmatched_reply",
		`{"method":"turn/completed","params":{"threadId":"` + thread + `","turn":{"id":"t","status":"budgetReached"}}}`: "stop_reason",
	} {
		out := decode(t, adapter.Input{Session: thread, Stdout: []byte(raw + "\n")})
		got := ""
		for _, o := range out.Observations {
			got = o.Kind
			if code, ok := Suspends(o); ok {
				got = code
			}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}

func TestHostFolderSettings(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "a.b \"quoted\" = {}")
	sub := filepath.Join(root, "src")
	for _, dir := range []string{filepath.Join(home, ".codex"), filepath.Join(root, ".git"), sub} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	settings := filepath.Join(home, ".codex", "config.toml")
	for _, threadID := range []string{"", thread} {
		for _, tc := range []struct {
			config string
			want   bool
		}{
			{"", true},
			{"[projects.'/elsewhere']\ntrust_level='untrusted'", true},
			{"[projects.'" + root + "']\ntrust_level='untrusted'", false},
			{"[projects.'" + sub + "']\ntrust_level='untrusted'", false},
			{"[unreadable", false},
		} {
			if err := os.WriteFile(settings, []byte(tc.config), 0600); err != nil {
				t.Fatal(err)
			}
			project, err := Project.At(t.Context(), ops.Host(home), sub)
			if err != nil {
				t.Fatal(err)
			}
			cmd, err := Command(home, Start{Folder: sub, Thread: threadID, FullAccess: true, Project: project})
			want := []string{home + "/.local/bin/codex", "app-server", "--stdio"}
			if tc.want {
				want = append(want, "-c", fmt.Sprintf(`projects={%q={trust_level="trusted"}}`, root))
			}
			if err != nil || !reflect.DeepEqual(cmd.Args, want) {
				t.Errorf("%q: %q, %v", tc.config, cmd.Args, err)
			}
		}
	}
}

func TestInstalled(t *testing.T) {
	home := t.TempDir()
	command, target := filepath.Join(home, ".local/bin/codex"), filepath.Join(home, "codex")
	is := func(what string, want bool) {
		t.Helper()
		if got, err := Installed.At(t.Context(), at(home), struct{}{}); got != want || err != nil {
			t.Errorf("%s: %v, %v", what, got, err)
		}
	}
	is("nothing", false)
	if err := errors.Join(os.MkdirAll(filepath.Dir(command), 0700), os.Symlink(target, command)); err != nil {
		t.Fatal(err)
	}
	is("a link to nothing", false)
	if err := os.WriteFile(target, nil, 0700); err != nil {
		t.Fatal(err)
	}
	is("a link to a program", true)
}

func TestLoggedOut(t *testing.T) {
	for name, tc := range map[string]struct {
		login  bool
		config string // "-" for a folder in its place
		want   bool
	}{
		"nothing":            {false, "", true},
		"a login":            {true, "", false},
		"settings":           {false, "model = \"big-1\"\n[projects.\"/work\"]\ntrust_level = \"trusted\"\n", true},
		"the usual provider": {false, "model_provider = \"openai\"\ncli_auth_credentials_store = \"file\"", true},
		"another provider":   {false, `model_provider = "mock"`, false},
		"another store":      {false, `cli_auth_credentials_store = "keyring"`, false},
		"a profile":          {false, `profile = "work"`, false},
		"broken settings":    {false, "model = ", false},
		"no settings file":   {false, "-", false},
	} {
		home := t.TempDir()
		dir := filepath.Join(home, ".codex")
		err := os.Mkdir(dir, 0700)
		if tc.login {
			err = errors.Join(err, os.WriteFile(filepath.Join(dir, "auth.json"), nil, 0600))
		}
		if tc.config == "-" {
			err = errors.Join(err, os.Mkdir(filepath.Join(dir, "config.toml"), 0700))
		} else if tc.config != "" {
			err = errors.Join(err, os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.config), 0600))
		}
		if err != nil {
			t.Fatal(err)
		}
		if got, err := LoggedOut.At(t.Context(), at(home), struct{}{}); got != tc.want || err != nil {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}

// A folder's path that no system call takes is refused.
func TestLongFolder(t *testing.T) {
	home, folder := at(t.TempDir()), strings.Repeat("/\x01", 2048)
	if got, err := Project.At(t.Context(), home, folder); got != "" || !errors.Is(err, ErrInput) {
		t.Errorf("%d bytes, %v", len(got), err)
	}
	if got, err := Project.At(t.Context(), home, folder[:4000]); got != folder[:4000] || err != nil {
		t.Errorf("a long one: %d bytes, %v", len(got), err)
	}
}

func TestWorktreeTrust(t *testing.T) {
	home := t.TempDir()
	main := filepath.Join(home, "main")
	admin := filepath.Join(main, ".git", "worktrees", "linked")
	tree := filepath.Join(home, "linked")
	sub := filepath.Join(tree, "src")
	for _, dir := range []string{filepath.Join(home, ".codex"), admin, sub} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want string) {
		t.Helper()
		if got := processProject(home, sub); got != want {
			t.Errorf("process trust for %q, want %q", got, want)
		}
	}
	marker := filepath.Join(tree, ".git")
	write(marker, "not a git directory\n")
	expect("")
	write(marker, "gitdir: ../main/.git/worktrees/linked\n")
	expect(tree) // a separate Git directory has no commondir
	common := filepath.Join(admin, "commondir")
	write(common, "../../missing\n")
	expect("")
	write(common, "../..\n")
	expect(tree)
	settings := filepath.Join(home, ".codex", "config.toml")
	for _, dir := range []string{main, main + "/.git", home, "/"} {
		write(settings, "[projects.'"+dir+"']\ntrust_level='untrusted'\n")
		expect("")
	}
	write(settings, "")
	bare := filepath.Join(home, "bare.git")
	if err := os.Mkdir(bare, 0700); err != nil {
		t.Fatal(err)
	}
	write(common, bare+"\n")
	expect(tree)
	write(settings, "[projects.'"+bare+"']\ntrust_level='untrusted'\n")
	expect("")
}
