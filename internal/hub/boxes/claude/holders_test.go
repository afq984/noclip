package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHolders(t *testing.T) {
	home := t.TempDir()
	if all, bad, err := Holders(home); len(all)+len(bad) > 0 || err != nil {
		t.Fatal("without a registry:", all, bad, err)
	}
	dir := home + "/.claude/sessions"
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	machine, _ := os.ReadFile("/etc/machine-id")
	space, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		t.Fatal(err)
	}
	domain := "linux:" + strings.TrimSpace(string(machine)) + ":" + space
	start := func() (*exec.Cmd, string) {
		c := exec.Command("/bin/sleep", "600")
		c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Process.Kill(); c.Wait() })
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", c.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		_, after, _ := strings.Cut(string(stat), ") ")
		return c, strings.Fields(after)[19]
	}
	put := func(pid int, b string) string {
		path := fmt.Sprintf("%s/%d.json", dir, pid)
		if err := os.WriteFile(path, []byte(b), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	var want []Holder
	bad := map[int]string{}
	for i, tc := range []struct {
		domain, start string // if not its own
		change        map[string]any
		want          *Holder
		bad           string
	}{
		{want: &Holder{Session: s1, Entrypoint: "sdk-cli", Started: 7}, change: map[string]any{"entrypoint": "sdk-cli", "startedAt": 7}},
		{want: &Holder{Session: s1, Entrypoint: Terminal, Started: 8}, change: map[string]any{"entrypoint": "cli", "startedAt": 8}},
		{want: &Holder{Session: s1}},
		{domain: "linux::pid:[1]"},
		{start: "1"},
		{change: map[string]any{"sessionId": nil}, bad: "no sessionId"},
		{change: map[string]any{"pad": strings.Repeat("p", maxEntry)}, bad: "oversized"},
	} {
		c, began := start()
		if tc.start != "" {
			began = tc.start
		}
		in := domain
		if tc.domain != "" {
			in = tc.domain
		}
		pid := c.Process.Pid
		put(pid, file(pid, s1, began, in, tc.change))
		if tc.want != nil {
			tc.want.PID = pid
			want = append(want, *tc.want)
		}
		if tc.bad != "" {
			bad[pid] = tc.bad
		}
		if i == 0 { // a pipe in an entry's place holds nobody up
			c, _ := start()
			if err := syscall.Mkfifo(fmt.Sprintf("%s/%d.json", dir, c.Process.Pid), 0600); err != nil {
				t.Fatal(err)
			}
			bad[c.Process.Pid] = "unreadable"
		}
	}
	gone, began := start()
	put(gone.Process.Pid, file(gone.Process.Pid, s1, began, domain, nil))
	gone.Process.Kill() // a zombie until it is waited for
	time.Sleep(50 * time.Millisecond)
	os.WriteFile(dir+"/7.key", nil, 0600)

	all, why, err := Holders(home)
	if err != nil {
		t.Fatal(err)
	}
	byPID := func(a, b Holder) int { return a.PID - b.PID }
	slices.SortFunc(all, byPID)
	slices.SortFunc(want, byPID)
	if !slices.Equal(all, want) || !reflect.DeepEqual(why, bad) {
		t.Fatalf("got %+v %v\nwant %+v %v", all, why, want, bad)
	}
	gone.Wait()
	if again, _, _ := Holders(home); len(again) != len(all) {
		t.Fatal(again)
	}
}

func TestOthers(t *testing.T) {
	run, later := Holder{1, s1, "sdk-cli", 5}, Holder{2, s1, "sdk-cli", 6}
	term, early := Holder{3, s1, Terminal, 9}, Holder{4, s1, Terminal, 1}
	elsewhere := Holder{5, s2, Terminal, 1}
	for name, tc := range map[string]struct {
		all, others []Holder
		own         Holder
	}{
		"nobody":                          {},
		"another session":                 {all: []Holder{elsewhere}},
		"alone":                           {all: []Holder{elsewhere, run}, own: run},
		"a terminal":                      {all: []Holder{term, run}, own: run, others: []Holder{term}},
		"a terminal that ran before":      {all: []Holder{early, run}, own: run, others: []Holder{early}},
		"another run, and two terminals":  {all: []Holder{term, later, early, run}, own: run, others: []Holder{later, early, term}},
		"one without an entry of our own": {all: []Holder{term}, own: term},
	} {
		if own, others := Others(tc.all, s1); own != tc.own || !slices.Equal(others, tc.others) {
			t.Errorf("%s: %v %v", name, own, others)
		}
	}
}

func TestSaidElsewhere(t *testing.T) {
	at := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	own := Holder{1, s1, "sdk-cli", at.UnixMilli()}
	row := func(typ, entrypoint string, after time.Duration, content any, more ...string) string {
		f := map[string]any{"type": typ, "entrypoint": entrypoint, "timestamp": at.Add(after).Format(time.RFC3339Nano),
			"message": map[string]any{"role": typ, "content": content}}
		for i := 0; i < len(more); i += 2 {
			var v any
			if err := json.Unmarshal([]byte(more[i+1]), &v); err != nil {
				t.Fatal(err)
			}
			f[more[i]] = v
		}
		b, _ := json.Marshal(f)
		return string(b)
	}
	text := []map[string]string{{"type": "text", "text": "Done."}}
	agent, term := row("assistant", "sdk-cli", time.Second, text), row("assistant", "cli", 2*time.Second, text)
	const meta = `{"type":"cost-state","sessionId":"x"}`
	for name, tc := range map[string]struct {
		rows []string
		own  Holder
		want string
	}{
		"nothing":                   {nil, own, ""},
		"the agent alone":           {[]string{agent, meta}, own, ""},
		"the terminal last":         {[]string{agent, term, meta, meta}, own, Terminal},
		"the user in the terminal":  {[]string{agent, row("user", "cli", 2*time.Second, "And now?")}, own, Terminal},
		"another program":           {[]string{agent, row("user", "claude-vscode", 2*time.Second, "And now?")}, own, "claude-vscode"},
		"the agent after it":        {[]string{term, agent}, own, ""},
		"another run with -p":       {[]string{agent, row("user", "sdk-cli", time.Second, "Other.")}, own, ""},
		"before the agent began":    {[]string{row("assistant", "cli", -time.Millisecond, text)}, own, ""},
		"no entry of the agent's":   {[]string{agent, term}, Holder{}, ""},
		"an unfinished row":         {[]string{agent, term[:40]}, own, ""},
		"no entrypoint in the rows": {[]string{agent, row("assistant", "", 2*time.Second, text)}, own, ""},
		// What the terminal writes without a word of the user's or Claude's.
		"only the notice of opening": {[]string{agent, row("user", "cli", 2*time.Second, "<task-notification>\n<task-id>b1</task-id>\n<status>stopped</status>\n</task-notification>",
			"promptSource", `"system"`, "origin", `{"kind":"task-notification"}`)}, own, ""},
		"only slash commands": {[]string{agent, row("user", "cli", 2*time.Second, "<command-name>/compact</command-name>\n<command-message>compact</command-message>\n<command-args></command-args>"),
			row("user", "cli", 2*time.Second, "<local-command-stdout>Compacted</local-command-stdout>"),
			row("user", "cli", 2*time.Second, "## Context Usage", "isMeta", "true")}, own, ""},
		"a subagent's":      {[]string{agent, row("assistant", "cli", 2*time.Second, text, "isSidechain", "true")}, own, ""},
		"a tool's result":   {[]string{agent, row("user", "cli", 2*time.Second, []map[string]string{{"type": "tool_result", "tool_use_id": "t", "content": "x"}})}, own, ""},
		"no answer was due": {[]string{agent, row("assistant", "cli", 2*time.Second, []map[string]string{{"type": "text", "text": "No response requested."}}, "message", `{"model":"<synthetic>","content":[{"type":"text","text":"No response requested."}]}`)}, own, ""},
	} {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		body := strings.Join(tc.rows, "\n")
		if name != "an unfinished row" {
			body += "\n"
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if by, err := SaidElsewhere(path, tc.own); by != tc.want || err != nil {
			t.Errorf("%s: %q %v, want %q", name, by, err, tc.want)
		}
	}
	if _, err := SaidElsewhere(filepath.Join(t.TempDir(), "none"), own); err == nil {
		t.Error("no file is no error")
	}
}
