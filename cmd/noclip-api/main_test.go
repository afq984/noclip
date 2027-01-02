package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/msgwire"
)

// hub is a stand-in socket. It answers the i-th connection with answer(i),
// writing nothing for "" and closing, or holding the connection for "hold".
type hub struct {
	path     string
	mu       sync.Mutex
	requests []msgwire.Request
}

func listen(t *testing.T, path string, answer func(int) string) *hub {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	h := &hub{path: path}
	release := make(chan struct{})
	var wg sync.WaitGroup
	t.Cleanup(func() { close(release); l.Close(); wg.Wait() })
	wg.Go(func() {
		for i := 0; ; i++ {
			c, err := l.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer c.Close()
				line, err := bufio.NewReader(c).ReadBytes('\n')
				var q msgwire.Request
				if err != nil || json.Unmarshal(line, &q) != nil || len(line) > msgwire.MaxRequest {
					t.Errorf("request %.200q: %v", line, err)
					return
				}
				h.mu.Lock()
				h.requests = append(h.requests, q)
				h.mu.Unlock()
				switch a := answer(i); a {
				case "hold":
					<-release
				default:
					io.WriteString(c, a)
				}
			})
		}
	})
	return h
}

func (h *hub) got() []msgwire.Request {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.requests)
}

func always(a string) func(int) string { return func(int) string { return a } }

var quick = timing{400 * time.Millisecond, 100 * time.Millisecond, 10 * time.Millisecond}

func command(socket, stdin string, t timing, args ...string) (int, string, string) {
	var out, errs strings.Builder
	env := map[string]string{msgwire.SocketEnv: socket, msgwire.TokenEnv: "j-1.mac"}
	code := run(args, strings.NewReader(stdin), &out, &errs, func(k string) string { return env[k] }, t)
	return code, out.String(), errs.String()
}

const ok = `{"ok":true,"agent":"a-2","name":"ui"}` + "\n"

func TestRequests(t *testing.T) {
	for _, c := range []struct {
		args []string
		want msgwire.Request
		out  string
	}{
		{[]string{"start", "--name", "ui", "--folder", "/d/ui", "--model", "default"},
			msgwire.Request{Op: "start", Name: "ui", Folder: "/d/ui", Model: "default", Text: "<a> & b\nc"},
			"Started ui (a-2). You'll get its last message when its turn ends.\n"},
		{[]string{"start", "--name", "ui", "--folder", "/d/ui", "--model", "default", "--effort", "high"},
			msgwire.Request{Op: "start", Name: "ui", Folder: "/d/ui", Model: "default", Effort: "high", Text: "<a> & b\nc"},
			"Started ui (a-2). You'll get its last message when its turn ends.\n"},
		{[]string{"start", "--harness", "codex", "--name", "ui", "--effort", "low"}, msgwire.Request{Op: "start", Name: "ui", Harness: "codex", Effort: "low", Text: "<a> & b\nc"},
			"Started ui (a-2). You'll get its last message when its turn ends.\n"},
		{[]string{"send", "starter"}, msgwire.Request{Op: "send", To: "starter", Text: "<a> & b\nc"},
			"Saved for ui. It goes in as soon as it can.\n"},
		{[]string{"rename", "--name", "ui"}, msgwire.Request{Op: "rename", Name: "ui"}, "You're now called ui.\n"},
		{[]string{"rename", "--name", "ui", "a-2"}, msgwire.Request{Op: "rename", Name: "ui", To: "a-2"}, "a-2 is now called ui.\n"},
	} {
		h := listen(t, filepath.Join(t.TempDir(), "s"), always(ok))
		code, out, errs := command(h.path, "<a> & b\nc\n", quick, c.args...)
		if code != done || out != c.out || errs != "" {
			t.Fatalf("%v: %d %q %q", c.args, code, out, errs)
		}
		q := h.got()[0]
		keyed := c.want.Op != "rename" // saying a name again does no harm
		if keyed != (len(q.Key) >= 16 && len(q.Key) <= 64) {
			t.Errorf("key %q", q.Key)
		}
		c.want.V, c.want.Token, c.want.Key = msgwire.Version, "j-1.mac", q.Key
		if c.want.Op == "start" && c.want.Effort != "" {
			c.want.V = msgwire.EffortVersion
		}
		if !reflect.DeepEqual(q, c.want) {
			t.Errorf("got %+v\nwant %+v", q, c.want)
		}
		command(h.path, "x", quick, c.args...)
		if keyed && h.got()[1].Key == q.Key {
			t.Error("two invocations have one key")
		}
	}
}

func TestList(t *testing.T) {
	since := time.Now().Add(-90 * time.Second).UnixMilli()
	b, _ := json.Marshal(msgwire.Answer{OK: true, More: 2, Agents: []msgwire.Agent{
		{Agent: "a-2", Name: "ui", Harness: "claude", State: "working", Model: "Big 1.0", Effort: "high", Since: since},
		{Agent: "a-3", Name: "db", Harness: "codex", State: "idle"}}})
	h := listen(t, filepath.Join(t.TempDir(), "s"), always(string(b)+"\n"))
	// The message isn't read: list has none.
	code, out, errs := command(h.path, "", quick, "list")
	if code != done || !strings.HasPrefix(out, "a-2  ui  working for 1m3") ||
		!strings.HasSuffix(out, "\na-3  db  idle\n2 older ones aren't shown.\n") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	if q := h.got()[0]; !reflect.DeepEqual(q, msgwire.Request{V: 1, Op: "list", Token: "j-1.mac"}) {
		t.Errorf("%+v", q)
	}

	// Structured JSON output includes harness, model/effort if known, and duration.
	code, out, errs = command(h.path, "", quick, "list", "--json")
	if code != done || errs != "" {
		t.Fatalf("list --json: %d %q %q", code, out, errs)
	}
	var got listJSON
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("list --json unmarshal: %v (%q)", err, out)
	}
	if got.More != 2 || len(got.Agents) != 2 {
		t.Fatalf("list --json: %+v", got)
	}
	a0, a1 := got.Agents[0], got.Agents[1]
	if a0.Agent != "a-2" || a0.Name != "ui" || a0.Harness != "claude" || a0.State != "working" ||
		a0.Model != "Big 1.0" || a0.Effort != "high" || a0.Since != since ||
		!strings.HasPrefix(a0.Duration, "1m3") || a0.DurationMs == nil || *a0.DurationMs < 89000 || *a0.DurationMs > 95000 {
		t.Errorf("list --json agent 0: %+v", a0)
	}
	if a1.Agent != "a-3" || a1.Name != "db" || a1.Harness != "codex" || a1.State != "idle" ||
		a1.Model != "" || a1.Effort != "" || a1.Since != 0 || a1.Duration != "" || a1.DurationMs != nil {
		t.Errorf("list --json agent 1: %+v", a1)
	}

	h = listen(t, filepath.Join(t.TempDir(), "s"), always(`{"ok":true}`+"\n"))
	if _, out, _ := command(h.path, "", quick, "list"); out != "You haven't started any agent.\n" {
		t.Errorf("%q", out)
	}
	if code, out, errs := command(h.path, "", quick, "list", "--json"); code != done || errs != "" || out != "{\"agents\":[]}\n" {
		t.Errorf("empty list --json: %d %q %q", code, out, errs)
	}
}

func TestModels(t *testing.T) {
	ans := msgwire.Answer{
		OK: true,
		Harnesses: []msgwire.Harness{
			{Harness: "claude", Name: "Claude Code", Models: []msgwire.Model{
				{Value: "default", Name: "Default", Description: "Fast & smart", Efforts: []string{"low", "medium", "high"}},
				{Value: "small", Name: "Small"},
			}},
			{Harness: "codex", Name: "Codex", Models: []msgwire.Model{
				{Value: "vast-3", Name: "Vast 3.0", Description: "For hard work", Efforts: []string{"low", "high"}, DefaultEffort: "low"},
				{Value: "swift-3", Name: "swift-3"},
			}},
			{Harness: "agy", Name: "Antigravity", Models: []msgwire.Model{}},
		},
	}
	b, _ := json.Marshal(ans)
	h := listen(t, filepath.Join(t.TempDir(), "s"), always(string(b)+"\n"))
	code, out, errs := command(h.path, "", quick, "models")
	wantText := "claude (Claude Code)\n" +
		"  default  Default  efforts: low, medium, high\n" +
		"  small  Small\n\n" +
		"codex (Codex)\n" +
		"  vast-3  Vast 3.0  efforts: low (default), high\n" +
		"  swift-3\n\n" +
		"agy (Antigravity)\n" +
		"  (no saved model list)\n"
	if code != done || errs != "" || out != wantText {
		t.Fatalf("models text: %d %q %q\nwant:\n%q", code, out, errs, wantText)
	}
	if q := h.got()[0]; !reflect.DeepEqual(q, msgwire.Request{V: 1, Op: "models", Token: "j-1.mac"}) {
		t.Errorf("%+v", q)
	}

	code, out, errs = command(h.path, "", quick, "models", "--json")
	if code != done || errs != "" || strings.Contains(out, `\u0026`) {
		t.Fatalf("models --json: %d %q %q", code, out, errs)
	}
	var got struct {
		Harnesses []msgwire.Harness `json:"harnesses"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("models --json unmarshal: %v (%q)", err, out)
	}
	if !reflect.DeepEqual(got.Harnesses, ans.Harnesses) {
		t.Errorf("models --json got %+v\nwant %+v", got.Harnesses, ans.Harnesses)
	}

	h = listen(t, filepath.Join(t.TempDir(), "s"), always(`{"ok":true}`+"\n"))
	if _, out, _ := command(h.path, "", quick, "models"); out != "No harnesses are offered here.\n" {
		t.Errorf("empty models: %q", out)
	}
	if code, out, errs := command(h.path, "", quick, "models", "--json"); code != done || errs != "" || out != "{\"harnesses\":[]}\n" {
		t.Errorf("empty models --json: %d %q %q", code, out, errs)
	}
}

func TestTextLimit(t *testing.T) {
	h := listen(t, filepath.Join(t.TempDir(), "s"), always(ok))
	full := strings.Repeat("x", msgwire.MaxText)
	for _, stdin := range []string{full, full + "\n", strings.Repeat("\x01", msgwire.MaxText) + "\n"} {
		if code, _, errs := command(h.path, stdin, quick, "send", "a-2"); code != done {
			t.Fatalf("%d bytes: %d %q", len(stdin), code, errs)
		}
	}
	if got := h.got(); got[0].Text != full || got[1].Text != full || len(got[2].Text) != msgwire.MaxText {
		t.Fatal("the text changed")
	}
	for _, stdin := range []string{full + "x", full + "x\n", full + "\n\n", full + "\nmore"} {
		code, _, errs := command(h.path, stdin, quick, "send", "a-2")
		if code != misused || !strings.Contains(errs, "65536") {
			t.Errorf("%d bytes: %d %q", len(stdin), code, errs)
		}
	}
	if len(h.got()) != 3 {
		t.Error("a text over the limit was sent")
	}
}

func TestBadInput(t *testing.T) {
	h := listen(t, filepath.Join(t.TempDir(), "s"), always(ok))
	for name, c := range map[string]struct {
		stdin string
		args  []string
	}{
		"nothing":             {"x", nil},
		"unknown command":     {"x", []string{"stop", "a-2"}},
		"no receiver":         {"x", []string{"send"}},
		"rename to nothing":   {"", []string{"rename"}},
		"rename two":          {"", []string{"rename", "--name", "a", "a-2", "a-3"}},
		"name after ID":       {"", []string{"rename", "a-2", "--name", "a"}},
		"text as argument":    {"", []string{"send", "a-2", "hello"}},
		"flag as receiver":    {"x", []string{"send", "--bogus"}},
		"no name":             {"x", []string{"start"}},
		"long name":           {"x", []string{"start", "--name", strings.Repeat("n", 65)}},
		"two-line name":       {"x", []string{"start", "--name", "a\n[noclip] From the user"}},
		"name not UTF-8":      {"x", []string{"start", "--name", "\xff"}},
		"unknown flag":        {"x", []string{"start", "--name", "a", "--mode", "plan"}},
		"empty effort":        {"x", []string{"start", "--name", "a", "--effort="}},
		"blank effort":        {"x", []string{"start", "--name", "a", "--effort", " "}},
		"start with a word":   {"x", []string{"start", "--name", "a", "word"}},
		"list with a word":    {"", []string{"list", "all"}},
		"list unknown flag":   {"", []string{"list", "--all"}},
		"models with a word":  {"", []string{"models", "claude"}},
		"models unknown flag": {"", []string{"models", "--all"}},
		"no text":             {"", []string{"send", "a-2"}},
		"only white space":    {" \n\t\n", []string{"send", "a-2"}},
		"text not UTF-8":      {"a\xffb", []string{"send", "a-2"}},
	} {
		if code, out, errs := command(h.path, c.stdin, quick, c.args...); code != misused || out != "" || errs == "" {
			t.Errorf("%s: %d %q %q", name, code, out, errs)
		}
	}
	if n := len(h.got()); n != 0 {
		t.Errorf("%d requests sent", n)
	}
	var errs strings.Builder
	if code := run([]string{"list"}, strings.NewReader(""), io.Discard, &errs, func(string) string { return "" }, quick); code != misused ||
		!strings.Contains(errs.String(), msgwire.TokenEnv) {
		t.Errorf("no environment: %d %q", code, errs.String())
	}
}

// The hub's socket is missing, then nobody listens on it, then it answers: one
// request, with one key, gets through.
func TestHubAwayAndBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	long := timing{5 * time.Second, time.Second, 10 * time.Millisecond}
	ended := make(chan int)
	go func() {
		code, _, _ := command(path, "x", long, "send", "a-2")
		ended <- code
	}()
	time.Sleep(50 * time.Millisecond)
	dead, err := net.ListenUnix("unix", &net.UnixAddr{Name: path + "2", Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	dead.SetUnlinkOnClose(false)
	dead.Close()
	if err := os.Rename(path+"2", path); err != nil { // connection refused
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	h := listen(t, path, always(ok))
	if code := <-ended; code != done || len(h.got()) != 1 {
		t.Fatalf("%d, %d requests", code, len(h.got()))
	}
}

// A start can outlast a connection: the hub says it can't tell yet, then gives
// the saved answer to the same key.
func TestSlowStart(t *testing.T) {
	h := listen(t, filepath.Join(t.TempDir(), "s"), func(i int) string {
		time.Sleep(60 * time.Millisecond)
		if i < 3 {
			return `{"ok":false,"error":"unknown","message":"still starting"}` + "\n"
		}
		return ok
	})
	slow := timing{5 * time.Second, time.Second, 10 * time.Millisecond}
	code, out, errs := command(h.path, "task", slow, "start", "--name", "ui")
	got := h.got()
	if code != done || !strings.HasPrefix(out, "Started ui (a-2).") || len(got) != 4 || !reflect.DeepEqual(got[0], got[3]) {
		t.Fatalf("%d %q %q, %d requests", code, out, errs, len(got))
	}
}

// A socket's address holds 108 bytes. The host's state folder may be deeper.
func TestLongSocketPath(t *testing.T) {
	short := t.TempDir()
	h := listen(t, filepath.Join(short, "s"), always(ok))
	deep := filepath.Join(t.TempDir(), strings.Repeat("d", 120))
	if err := os.Symlink(short, deep); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := command(filepath.Join(deep, "s"), "x", quick, "send", "a-2"); code != done || len(h.got()) != 1 {
		t.Fatalf("%d %q", code, errs)
	}
}

func TestNeverThere(t *testing.T) {
	code, _, errs := command(filepath.Join(t.TempDir(), "s"), "x", quick, "send", "a-2")
	if code != unreached || !strings.Contains(errs, "Nothing was saved") {
		t.Fatalf("%d %q", code, errs)
	}
}

// Attempts that end without an answer are repeated with the same key.
func TestRepeats(t *testing.T) {
	for name, first := range map[string]string{
		"closed":         "",
		"held":           "hold",
		"half an answer": `{"ok":true`,
		"not JSON":       "Saved\n",
		"no verdict":     "{}\n",
		"busy":           `{"ok":false,"error":"busy","message":"the box is recovering"}` + "\n",
		"unknown":        `{"ok":false,"error":"unknown","message":"the save failed"}` + "\n",
	} {
		h := listen(t, filepath.Join(t.TempDir(), "s"), func(i int) string {
			if i < 2 {
				return first
			}
			return ok
		})
		code, out, errs := command(h.path, "x", quick, "send", "a-2")
		got := h.got()
		if code != done || out == "" || len(got) != 3 || !reflect.DeepEqual(got[0], got[1]) || !reflect.DeepEqual(got[1], got[2]) {
			t.Errorf("%s: %d %q %q, %d requests", name, code, out, errs, len(got))
		}
	}
}

// An attempt that starts just before the patience is up still gets its time.
func TestLateAttempt(t *testing.T) {
	h := listen(t, filepath.Join(t.TempDir(), "s"), func(int) string { time.Sleep(200 * time.Millisecond); return ok })
	code, _, errs := command(h.path, "x", timing{100 * time.Millisecond, 2 * time.Second, 10 * time.Millisecond}, "send", "a-2")
	if code != done {
		t.Fatal(code, errs)
	}
}

func TestEnds(t *testing.T) {
	refusal := func(error string) string { return `{"ok":false,"error":"` + error + `","message":"why not"}` + "\n" }
	for name, c := range map[string]struct {
		answers []string // the last one repeats
		args    []string
		code    int
		says    string
	}{
		"refused":                       {[]string{refusal("limit")}, []string{"send", "a-2"}, refused, "why not"},
		"refused after busy":            {[]string{refusal("busy"), refusal("limit")}, []string{"send", "a-2"}, refused, "why not"},
		"refused after silence":         {[]string{"", refusal("not_running")}, []string{"send", "a-2"}, refused, "why not"},
		"never answers":                 {[]string{"hold"}, []string{"send", "a-2"}, unsure, "may come twice"},
		"never answers a start":         {[]string{""}, []string{"start", "--name", "a"}, unsure, "noclip-api list"},
		"never answers a list":          {[]string{""}, []string{"list"}, unreached, "didn't answer"},
		"never answers models":          {[]string{""}, []string{"models"}, unreached, "didn't answer"},
		"silence then bad token list":   {[]string{"", refusal("token")}, []string{"list"}, refused, "why not"},
		"silence then bad token models": {[]string{"", refusal("token")}, []string{"models"}, refused, "why not"},
		"busy to the end":               {[]string{refusal("busy")}, []string{"send", "a-2"}, unreached, "Nothing was saved"},
		"silence, then busy":            {[]string{"", refusal("busy")}, []string{"send", "a-2"}, unsure, "may have been saved"},
		"silence, then a bad token":     {[]string{"", refusal("token")}, []string{"send", "a-2"}, unsure, "may have been saved"},
		"a bad token":                   {[]string{refusal("token")}, []string{"send", "a-2"}, refused, "why not"},
		// Only the first line of an answer counts.
		"answers twice":       {[]string{ok + refusal("limit")}, []string{"send", "a-2"}, done, ""},
		"refuses, then saved": {[]string{refusal("limit") + ok}, []string{"send", "a-2"}, refused, "why not"},
		"an endless answer":   {[]string{strings.Repeat(" ", msgwire.MaxAnswer) + ok}, []string{"send", "a-2"}, unsure, "no whole answer"},
	} {
		h := listen(t, filepath.Join(t.TempDir(), "s"), func(i int) string { return c.answers[min(i, len(c.answers)-1)] })
		start := time.Now()
		code, _, errs := command(h.path, "x", quick, c.args...)
		if code != c.code || !strings.Contains(errs, c.says) || strings.Contains(errs, "j-1.mac") {
			t.Errorf("%s: %d %q", name, code, errs)
		}
		if took := time.Since(start); took > quick.patience+2*time.Second {
			t.Errorf("%s took %s", name, took)
		}
	}
}

func TestHelp(t *testing.T) {
	for _, tc := range []struct{ args, words []string }{
		{[]string{"--help"}, []string{"start --name", "--effort LEVEL", "send AGENT-ID", "rename --name", "list [--json]", "models [--json]", "start --help", "present --help", "standard input"}},
		{[]string{"start", "--help"}, []string{"--name NAME", "--harness", "--folder DIR", "--model MODEL", "--effort LEVEL", "noclip-api models", "standard input"}},
		{[]string{"present", "--help"}, []string{"--jj REV", "OLD NEW", "standard input", "--jj @", "old.toml new.toml", "git diff | noclip-api present", "--change ID to add a revision", "--change c7"}},
	} {
		var out, errs strings.Builder
		if code := run(tc.args, nil, &out, &errs, nil, quick); code != 0 || errs.Len() != 0 {
			t.Errorf("%v: exit %d, stderr %q", tc.args, code, errs.String())
		}
		for _, word := range tc.words {
			if !strings.Contains(out.String(), word) {
				t.Errorf("%v: missing %q in %q", tc.args, word, out.String())
			}
		}
	}
}

// A rolled-back v1 hub rejects effort-bearing starts (v: 2) instead of silently
// dropping --effort, and the client stops without retrying; ordinary starts
// still use v: 1 and succeed.
func TestMixedVersionEffort(t *testing.T) {
	v1Reject := `{"ok":false,"error":"bad_request","message":"noclip can't read this request. Nothing was sent."}` + "\n"
	h := listen(t, filepath.Join(t.TempDir(), "s"), func(int) string { return v1Reject })
	code, out, errs := command(h.path, "task", quick, "start", "--name", "ui", "--effort", "high")
	if code != refused || out != "" || !strings.Contains(errs, "Nothing was sent") {
		t.Fatalf("v1 hub with --effort: %d %q %q", code, out, errs)
	}
	if got := h.got(); len(got) != 1 || got[0].V != msgwire.EffortVersion || got[0].Effort != "high" {
		t.Fatalf("expected 1 v2 request without retries, got %+v", got)
	}

	// Retry path: busy followed by v1 refusal resends the same v2 request once and exits refused (1).
	h2 := listen(t, filepath.Join(t.TempDir(), "s"), func(i int) string {
		if i == 0 {
			return `{"ok":false,"error":"busy","message":"the box is recovering"}` + "\n"
		}
		return v1Reject
	})
	code, _, errs = command(h2.path, "task", quick, "start", "--name", "ui", "--effort", "high")
	if code != refused || !strings.Contains(errs, "Nothing was sent") {
		t.Fatalf("busy then v1 refusal: %d %q", code, errs)
	}
	if got := h2.got(); len(got) != 2 || !reflect.DeepEqual(got[0], got[1]) || got[0].V != msgwire.EffortVersion {
		t.Fatalf("expected 2 identical v2 requests, got %+v", got)
	}

	// Uncertain retry paths: lost answer or unknown on a v2 hub followed by a rolled-back v1
	// hub's bad_request must exit unsure (4) so the caller checks noclip-api list before retrying.
	for name, first := range map[string]string{
		"lost answer then v1 refusal": "",
		"unknown then v1 refusal":     `{"ok":false,"error":"unknown","message":"noclip is still working on it"}` + "\n",
	} {
		hu := listen(t, filepath.Join(t.TempDir(), "s"), func(i int) string {
			if i == 0 {
				return first
			}
			return v1Reject
		})
		code, out, errs := command(hu.path, "task", quick, "start", "--name", "ui", "--effort", "high")
		if code != unsure || out != "" || !strings.Contains(errs, "the retry was refused") || !strings.Contains(errs, "noclip-api list") {
			t.Errorf("%s: code=%d out=%q errs=%q", name, code, out, errs)
		}
		if got := hu.got(); len(got) != 2 || !reflect.DeepEqual(got[0], got[1]) || got[0].V != msgwire.EffortVersion {
			t.Errorf("%s: expected 2 identical v2 requests, got %+v", name, got)
		}
	}

	// Ordinary start without --effort still uses v: 1 and works against a v1 hub.
	h3 := listen(t, filepath.Join(t.TempDir(), "s"), always(ok))
	code, _, errs = command(h3.path, "task", quick, "start", "--name", "ui")
	if code != done || errs != "" {
		t.Fatalf("ordinary start on v1 hub: %d %q", code, errs)
	}
	if got := h3.got(); len(got) != 1 || got[0].V != msgwire.Version || got[0].Effort != "" {
		t.Fatalf("expected v1 start without effort, got %+v", got)
	}
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

// Failed writes during --json output return a non-zero exit code.
func TestJSONWriteError(t *testing.T) {
	h := listen(t, filepath.Join(t.TempDir(), "s"), always(`{"ok":true}`+"\n"))
	env := func(k string) string {
		return map[string]string{msgwire.SocketEnv: h.path, msgwire.TokenEnv: "j-1.mac"}[k]
	}
	for _, args := range [][]string{{"list", "--json"}, {"models", "--json"}} {
		var errs strings.Builder
		code := run(args, strings.NewReader(""), errWriter{errors.New("broken pipe")}, &errs, env, quick)
		if code != refused || !strings.Contains(errs.String(), "broken pipe") {
			t.Errorf("%v: code=%d stderr=%q", args, code, errs.String())
		}
	}
}
