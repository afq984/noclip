package claude

import (
	"fmt"
	"os"
	"os/exec"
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
