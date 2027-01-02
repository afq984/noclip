package main

import (
	"bufio"
	"encoding/json"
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
		c.want.V, c.want.Token, c.want.Key = 1, "j-1.mac", q.Key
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
		{Agent: "a-2", Name: "ui", State: "working", Since: since}, {Agent: "a-3", Name: "db", State: "idle"}}})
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
	h = listen(t, filepath.Join(t.TempDir(), "s"), always(`{"ok":true}`+"\n"))
	if _, out, _ := command(h.path, "", quick, "list"); out != "You haven't started any agent.\n" {
		t.Errorf("%q", out)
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
		if code != misused || !strings.Contains(errs, "16384") {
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
		"nothing":           {"x", nil},
		"unknown command":   {"x", []string{"stop", "a-2"}},
		"no receiver":       {"x", []string{"send"}},
		"rename to nothing": {"", []string{"rename"}},
		"rename two":        {"", []string{"rename", "--name", "a", "a-2", "a-3"}},
		"name after ID":     {"", []string{"rename", "a-2", "--name", "a"}},
		"text as argument":  {"", []string{"send", "a-2", "hello"}},
		"flag as receiver":  {"x", []string{"send", "--help"}},
		"no name":           {"x", []string{"start"}},
		"long name":         {"x", []string{"start", "--name", strings.Repeat("n", 65)}},
		"two-line name":     {"x", []string{"start", "--name", "a\n[noclip] From the user"}},
		"name not UTF-8":    {"x", []string{"start", "--name", "\xff"}},
		"unknown flag":      {"x", []string{"start", "--name", "a", "--mode", "plan"}},
		"start with a word": {"x", []string{"start", "--name", "a", "word"}},
		"list with a word":  {"", []string{"list", "all"}},
		"no text":           {"", []string{"send", "a-2"}},
		"only white space":  {" \n\t\n", []string{"send", "a-2"}},
		"text not UTF-8":    {"a\xffb", []string{"send", "a-2"}},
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
		"refused":                   {[]string{refusal("limit")}, []string{"send", "a-2"}, refused, "why not"},
		"refused after busy":        {[]string{refusal("busy"), refusal("limit")}, []string{"send", "a-2"}, refused, "why not"},
		"refused after silence":     {[]string{"", refusal("not_running")}, []string{"send", "a-2"}, refused, "why not"},
		"never answers":             {[]string{"hold"}, []string{"send", "a-2"}, unsure, "may come twice"},
		"never answers a start":     {[]string{""}, []string{"start", "--name", "a"}, unsure, "noclip-api list"},
		"never answers a list":      {[]string{""}, []string{"list"}, unreached, "didn't answer"},
		"busy to the end":           {[]string{refusal("busy")}, []string{"send", "a-2"}, unreached, "Nothing was saved"},
		"silence, then busy":        {[]string{"", refusal("busy")}, []string{"send", "a-2"}, unsure, "may have been saved"},
		"silence, then a bad token": {[]string{"", refusal("token")}, []string{"send", "a-2"}, unsure, "may have been saved"},
		"a bad token":               {[]string{refusal("token")}, []string{"send", "a-2"}, refused, "why not"},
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
		{[]string{"--help"}, []string{"start --name", "--effort LEVEL", "send AGENT-ID", "rename --name", "list", "start --help", "present --help", "standard input"}},
		{[]string{"start", "--help"}, []string{"--name NAME", "--harness", "--folder DIR", "--model MODEL", "--effort LEVEL", "standard input"}},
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
