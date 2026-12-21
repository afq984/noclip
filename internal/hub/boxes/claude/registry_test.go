package claude

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	testDomain = "linux:f83cf69fb5c541b1aecddbe5e1b3ac20:pid:[4026531836]"
	s1, s2     = "83dfa1a1-68f1-420b-b258-e1698e6c53cf", "07d5f11d-e5f5-4893-a74c-d0f2b7e7021a"
)

// report is a helper's report: its header, dir state, body lines and end.
func report(domain, dir string, body ...string) []byte {
	return []byte("noclip-registry 1\ndomain " + domain + "\ndir " + dir + "\n" + strings.Join(append(body, "end"), "\n") + "\n")
}

// stat is /proc/PID/stat in state state, with start time start, its command
// name comm.
func stat(pid int, comm, state, start string) string {
	return fmt.Sprintf("%d (%s) %s 2 1 1 0 -1 4194304 32245 0 0 0 33 3 0 0 16 -4 17 0 %s 5887733760 52027 0\n", pid, comm, state, start)
}

// entry is a body line for a live PID's file and its process's stat.
func entry(pid int, file, stat string) string {
	b := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	return fmt.Sprintf("entry %d.json %s %s", pid, b(file), b(stat))
}

// file is a registry entry as the pinned CLI writes it, with fields replaced
// or, given as nil, left out.
func file(pid int, session, start, domain string, change map[string]any) string {
	f := map[string]any{"pid": pid, "sessionId": session, "procStart": start, "pidDomain": domain, "status": "idle", "kind": "interactive"}
	for k, v := range change {
		if f[k] = v; v == nil {
			delete(f, k)
		}
	}
	b, _ := json.Marshal(f)
	return string(b)
}

// sized is a holder's entry of exactly n bytes.
func sized(n int) string {
	f := file(13, s1, "1", testDomain, map[string]any{"pad": ""})
	return file(13, s1, "1", testDomain, map[string]any{"pad": strings.Repeat("p", n-len(f))})
}

func TestParseRegistry(t *testing.T) {
	live := entry(13, file(13, s1, "35980331", testDomain, nil), stat(13, "claude", "S", "35980331"))
	held := func(change map[string]any) string {
		return entry(13, file(13, s1, "35980331", testDomain, change), stat(13, "claude", "S", "35980331"))
	}
	with := func(s string) string { return entry(13, file(13, s1, "35980331", testDomain, nil), s) }
	bad := func(why string) []string { return []string{"13.json: " + why} }
	for name, c := range map[string]struct {
		out      []byte
		holders  []string
		complete bool
		skipped  []string
	}{
		"no folder":     {report(testDomain, "missing"), nil, true, nil},
		"unreadable":    {report(testDomain, "unreadable"), nil, false, []string{"the sessions folder is unreadable"}},
		"empty":         {report(testDomain, "ok"), nil, true, nil},
		"no machine ID": {report("linux::pid:[4026533457]", "ok", entry(13, file(13, s1, "1", "linux::pid:[4026533457]", nil), stat(13, "claude", "S", "1"))), []string{s1}, true, nil},
		"live and idle": {report(testDomain, "ok", live), []string{s1}, true, nil},
		"live, running": {report(testDomain, "ok", with(stat(13, "claude", "R", "35980331"))), []string{s1}, true, nil},
		"a name in parens": {report(testDomain, "ok", entry(13, file(13, s1, "7", testDomain, nil), stat(13, "a) (b", "S", "7"))),
			[]string{s1}, true, nil},
		"two holders of one session, then another": {report(testDomain, "ok", live, entry(14, file(14, s1, "9", testDomain, nil), stat(14, "claude", "S", "9")),
			entry(15, file(15, s2, "9", testDomain, nil), stat(15, "claude", "S", "9"))), []string{s1, s2}, true, nil},
		"another domain":             {report(testDomain, "ok", held(map[string]any{"pidDomain": "linux::pid:[1]"})), nil, true, nil},
		"a gone PID":                 {report(testDomain, "ok", "gone 13.json"), nil, true, nil},
		"a zombie":                   {report(testDomain, "ok", with(stat(13, "claude", "Z", "35980331"))), nil, true, nil},
		"a dead process":             {report(testDomain, "ok", with(stat(13, "claude", "X", "35980331"))), nil, true, nil},
		"dead, as older kernels say": {report(testDomain, "ok", with(stat(13, "claude", "x", "35980331"))), nil, true, nil},
		"a reused PID":               {report(testDomain, "ok", with(stat(13, "claude", "S", "35980332"))), nil, true, nil},
		"no process facts":           {report(testDomain, "ok", with("")), nil, false, bad("its process can't be read")},
		"short process facts": {report(testDomain, "ok", with("13 (claude) S 2 1")), nil, false,
			bad("its process can't be read")},
		"another process's facts": {report(testDomain, "ok", with(stat(14, "claude", "S", "35980331"))), nil, false, bad("its process can't be read")},
		"a start time not a number": {report(testDomain, "ok", entry(13, file(13, s1, "x", testDomain, nil), stat(13, "claude", "S", "x"))), nil, false,
			bad("its process can't be read")},
		"an unreadable entry":  {report(testDomain, "ok", "unreadable 13.json"), nil, false, bad("unreadable")},
		"an oversized entry":   {report(testDomain, "ok", "big 13.json"), nil, false, bad("big")},
		"another PID":          {report(testDomain, "ok", held(map[string]any{"pid": 14})), nil, false, bad("its pid isn't its file name's")},
		"no PID":               {report(testDomain, "ok", held(map[string]any{"pid": nil})), nil, false, bad("no pid")},
		"a PID as a string":    {report(testDomain, "ok", held(map[string]any{"pid": "13"})), nil, false, bad("pid isn't a number")},
		"no domain":            {report(testDomain, "ok", held(map[string]any{"pidDomain": nil})), nil, false, bad("no pidDomain")},
		"an empty domain":      {report(testDomain, "ok", held(map[string]any{"pidDomain": ""})), nil, false, bad("empty pidDomain")},
		"a domain number":      {report(testDomain, "ok", held(map[string]any{"pidDomain": 7})), nil, false, bad("pidDomain isn't a string")},
		"a damaged domain":     {report(testDomain, "ok", held(map[string]any{"pidDomain": "unknown"})), nil, false, bad("pidDomain isn't a domain")},
		"no start time":        {report(testDomain, "ok", held(map[string]any{"procStart": nil})), nil, false, bad("no procStart")},
		"an empty start time":  {report(testDomain, "ok", held(map[string]any{"procStart": ""})), nil, false, bad("empty procStart")},
		"a start time integer": {report(testDomain, "ok", held(map[string]any{"procStart": 35980331})), nil, false, bad("procStart isn't a string")},
		"a start time word":    {report(testDomain, "ok", held(map[string]any{"procStart": "x"})), nil, false, bad("procStart isn't a canonical number")},
		// One start time has one spelling: another is unjudged, not reuse.
		"a leading zero": {report(testDomain, "ok", held(map[string]any{"procStart": "035980331"})), nil, false,
			bad("procStart isn't a canonical number")},
		"past 64 bits": {report(testDomain, "ok", held(map[string]any{"procStart": "18446744073709551616"})), nil, false,
			bad("procStart isn't a canonical number")},
		"a stat start with a leading zero": {report(testDomain, "ok", with(stat(13, "claude", "S", "035980331"))), nil, false,
			bad("its process can't be read")},
		"a state not a state": {report(testDomain, "ok", with(stat(13, "claude", "unknown", "35980331"))), nil, false,
			bad("its process can't be read")},
		"a state not known": {report(testDomain, "ok", with(stat(13, "claude", "Q", "35980331"))), nil, false,
			bad("its process can't be read")},
		"no session":           {report(testDomain, "ok", held(map[string]any{"sessionId": nil})), nil, false, bad("no sessionId")},
		"an empty session":     {report(testDomain, "ok", held(map[string]any{"sessionId": ""})), nil, false, bad("empty sessionId")},
		"a session not a UUID": {report(testDomain, "ok", held(map[string]any{"sessionId": "S"})), nil, false, bad("sessionId isn't a UUID")},
		"an empty file":        {report(testDomain, "ok", entry(13, "", stat(13, "claude", "S", "1"))), nil, false, bad("not a JSON object")},
		"a cut file":           {report(testDomain, "ok", entry(13, `{"pid":13,`, stat(13, "claude", "S", "1"))), nil, false, bad("not a JSON object")},
		"at the file bound":    {report(testDomain, "ok", entry(13, sized(maxEntry), stat(13, "claude", "S", "1"))), []string{s1}, true, nil},
		"over the file bound":  {report(testDomain, "ok", entry(13, sized(maxEntry+1), stat(13, "claude", "S", "1"))), nil, false, bad("oversized")},
		// Known holders stay, whatever comes before or after them.
		"a holder, then an odd entry": {report(testDomain, "ok", live, "odd"), []string{s1}, false, []string{"an entry that isn't a regular file named by a PID"}},
		"an odd entry, then a holder": {report(testDomain, "ok", "odd", live), []string{s1}, false, []string{"an entry that isn't a regular file named by a PID"}},
		"a holder, then too many":     {report(testDomain, "ok", live, "more"), []string{s1}, false, []string{"more entries than the bound"}},
		"a bad entry, then a holder":  {report(testDomain, "ok", held(map[string]any{"pid": nil}), live), []string{s1}, false, bad("no pid")},
	} {
		got, err := ParseRegistry(c.out)
		if want := (Registry{c.holders, c.complete, c.skipped}); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v %v, want %+v", name, got, err, want)
		}
	}
	// The pinned CLI's own entry, as the probe recorded it.
	if got, _ := ParseRegistry(report(testDomain, "ok", entry(1560990, `{"pid":1560990,"sessionId":"`+s1+`","startedAt":1797765245205,"procStart":"27225205",`+
		`"version":"2.1.332","kind":"interactive","entrypoint":"sdk-cli","pidDomain":"`+testDomain+`","status":"idle"}`, stat(1560990, "claude", "S", "27225205")))); !slices.Equal(got.Holders, []string{s1}) {
		t.Errorf("the probe's entry: %+v", got)
	}
}

// A report the parser can't use is an error, not an incomplete scan.
func TestParseRegistryErrors(t *testing.T) {
	good := report(testDomain, "ok", entry(13, file(13, s1, "1", testDomain, nil), stat(13, "claude", "S", "1")))
	for name, out := range map[string][]byte{
		"nothing":               nil,
		"another version":       []byte(strings.Replace(string(good), "noclip-registry 1", "noclip-registry 2", 1)),
		"no domain":             []byte(strings.Replace(string(good), "domain ", "place ", 1)),
		"a damaged domain":      []byte(strings.Replace(string(good), "pid:[", "net:[", 1)),
		"no end":                []byte(strings.TrimSuffix(string(good), "end\n")),
		"no last newline":       []byte(strings.TrimSuffix(string(good), "\n")),
		"data after the end":    append(slices.Clone(good), "odd\n"...),
		"another dir state":     report(testDomain, "unknown"),
		"entries, no folder":    report(testDomain, "missing", "odd"),
		"an unknown line":       report(testDomain, "ok", "mystery"),
		"more, not last":        report(testDomain, "ok", "more", "odd"),
		"a short entry":         report(testDomain, "ok", "entry 13.json e30="),
		"a bad entry name":      report(testDomain, "ok", "entry 013.json e30= MQ=="),
		"a long entry name":     report(testDomain, "ok", "entry 10000000.json e30= MQ=="),
		"a bad gone name":       report(testDomain, "ok", "gone 013.json"),
		"a bad big name":        report(testDomain, "ok", "big x.json"),
		"an unreadable no name": report(testDomain, "ok", "unreadable"),
		"bad file base64":       report(testDomain, "ok", "entry 13.json e30 MQ=="),
		"bad stat base64":       report(testDomain, "ok", "entry 13.json e30= MT"),
		"a byte over":           exactly(RegistryBound + 1),
	} {
		if got, err := ParseRegistry(out); !errors.Is(err, ErrRegistry) {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	// The whole report counts against the bound, end included.
	if at := exactly(RegistryBound); len(at) != RegistryBound {
		t.Fatal(len(at))
	} else if r, err := ParseRegistry(at); err != nil || !r.Complete {
		t.Errorf("at the bound: %+v %v", r, err)
	}
}

// exactly is a valid, complete report of n bytes: gone entries with six-digit
// names, 17 bytes a line, and seven-digit ones, 18.
func exactly(n int) []byte {
	base := len(report(testDomain, "ok"))
	for k := range 18 {
		if rest := n - base - 17*k; rest >= 0 && rest%18 == 0 {
			var body []string
			for i := range k {
				body = append(body, fmt.Sprintf("gone %d.json", 100000+i))
			}
			for i := range rest / 18 {
				body = append(body, fmt.Sprintf("gone %d.json", 5000000+i))
			}
			return report(testDomain, "ok", body...)
		}
	}
	panic("unreachable")
}

// The helper's command is fixed: only the home varies, and it must be a
// clean absolute path.
func TestRegistryCommand(t *testing.T) {
	cmd, err := RegistryCommand("/home/u")
	if err != nil || !slices.Equal(cmd.Args, []string{"/bin/bash", "-c", registryScript, "noclip-registry", "/home/u"}) ||
		!slices.Equal(cmd.Env, []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LC_ALL=C"}) || cmd.Dir != "/" {
		t.Errorf("%+v %v", cmd, err)
	}
	for _, home := range []string{"", "home/u", "/home/u/", "/home/../u"} {
		if _, err := RegistryCommand(home); !errors.Is(err, ErrStart) {
			t.Errorf("%q: %v", home, err)
		}
	}
}

// helper runs the real helper script on this computer for home, with any
// extra environment, and returns its output; its standard error must be empty.
func helper(t *testing.T, home string, env ...string) ([]byte, error) {
	t.Helper()
	cmd, _ := RegistryCommand("/home/u")
	run := exec.Command(cmd.Args[0], append(cmd.Args[1:4], home)...)
	var stderr bytes.Buffer
	run.Env, run.Dir, run.Stderr = append(cmd.Env, env...), cmd.Dir, &stderr
	out, err := run.Output()
	if stderr.Len() > 0 {
		t.Errorf("the helper wrote to its standard error: %q", stderr.Bytes())
	}
	return out, err
}

func scan(t *testing.T, home string) Registry {
	t.Helper()
	out, err := helper(t, home)
	if err != nil {
		t.Fatalf("the helper: %v", err)
	}
	r, err := ParseRegistry(out)
	if err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	return r
}

// hostDomain is this computer's PID domain, as the CLI forms it.
func hostDomain(t *testing.T) string {
	machine, _ := os.ReadFile("/etc/machine-id")
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		t.Fatal(err)
	}
	return "linux:" + strings.TrimSpace(string(machine)) + ":" + ns
}

// startOf is a process's start time, field 22 of its stat.
func startOf(t *testing.T, pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))[19]
}

func sleeper(t *testing.T) int {
	c := exec.Command("/bin/sleep", "60")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	return c.Process.Pid
}

// A folder the helper can't prove empty is incomplete: unreadable, behind an
// unsearchable parent, a file or a dangling link in its place. Missing means
// a readable parent lacks it.
func TestRegistryScriptFolder(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("permissions don't bind root")
	}
	home := t.TempDir()
	want := func(name string, complete bool) {
		t.Helper()
		if got := scan(t, home); got.Complete != complete || got.Holders != nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
	want("no .claude", true)
	os.Mkdir(home+"/.claude", 0700)
	want("no sessions folder", true)
	os.WriteFile(home+"/.claude/sessions", nil, 0600)
	want("a file in its place", false)
	os.Remove(home + "/.claude/sessions")
	os.Symlink("nowhere", home+"/.claude/sessions")
	want("a dangling link in its place", false)
	os.Remove(home + "/.claude/sessions")
	// A link to a folder, even one holding a live holder's entry.
	elsewhere := t.TempDir()
	os.Symlink(elsewhere, home+"/.claude/sessions")
	want("a link to an empty folder", false)
	holder := sleeper(t)
	os.WriteFile(fmt.Sprintf("%s/%d.json", elsewhere, holder), []byte(file(holder, s1, startOf(t, holder), hostDomain(t), nil)), 0600)
	want("a link to a folder with a holder", false)
	os.Remove(home + "/.claude/sessions")
	os.Mkdir(home+"/.claude/sessions", 0700)
	want("an empty folder", true)
	for _, c := range []struct {
		path string
		mode os.FileMode
	}{{"/.claude/sessions", 0400}, {"/.claude/sessions", 0300}, {"/.claude", 0400}, {"/.claude", 0}} {
		os.Chmod(home+c.path, c.mode)
		want(fmt.Sprintf("%s at %o", c.path, c.mode), false)
		os.Chmod(home+c.path, 0700)
	}
}

// The real script, against real processes, each reason alone: a live holder,
// a reused PID, a dead PID, a zombie, another domain, names that aren't
// candidates, an unreadable entry and one over the bound.
func TestRegistryScript(t *testing.T) {
	domain, home := hostDomain(t), t.TempDir()
	dir := home + "/.claude/sessions"
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(dir+"/"+name, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	dead := exec.Command("/bin/true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	zombie := exec.Command("/bin/true")
	if err := zombie.Start(); err != nil {
		t.Fatal(err)
	}
	defer zombie.Wait()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", zombie.Process.Pid)); bytes.Contains(b, []byte(") Z ")) {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("no zombie: %s", b)
		}
	}
	holder, foreign, self := sleeper(t), sleeper(t), os.Getpid()
	for pid, f := range map[int]string{
		holder:             file(holder, s1, startOf(t, holder), domain, nil),
		foreign:            file(foreign, s2, startOf(t, foreign), "linux::pid:[1]", nil),
		self:               file(self, s2, startOf(t, self)+"1", domain, nil),
		dead.Process.Pid:   file(dead.Process.Pid, s2, "1", domain, nil),
		zombie.Process.Pid: file(zombie.Process.Pid, s2, startOf(t, zombie.Process.Pid), domain, nil),
	} {
		write(fmt.Sprintf("%d.json", pid), f, 0600)
	}
	write("notes.txt", "", 0600) // not a candidate at all
	if got := scan(t, home); !got.Complete || !slices.Equal(got.Holders, []string{s1}) {
		t.Errorf("live, foreign, reused, dead and zombie: %+v", got)
	}
	// Each reason alone, beside the holder.
	other := sleeper(t)
	for name, c := range map[string]struct {
		make func(string)
		why  string
	}{
		"a name with a word":    {func(n string) { write("notes.json", "{}", 0600) }, "an entry that isn't a regular file named by a PID"},
		"a leading zero":        {func(n string) { write("01.json", "{}", 0600) }, "an entry that isn't a regular file named by a PID"},
		"eight digits":          {func(n string) { write("10000000.json", "{}", 0600) }, "an entry that isn't a regular file named by a PID"},
		"a folder":              {func(n string) { os.Mkdir(dir+"/"+n, 0700) }, "an entry that isn't a regular file named by a PID"},
		"a link":                {func(n string) { os.Symlink(dir+"/"+strconv.Itoa(holder)+".json", dir+"/"+n) }, "an entry that isn't a regular file named by a PID"},
		"an unreadable entry":   {func(n string) { write(n, file(other, s2, "1", domain, nil), 0) }, strconv.Itoa(other) + ".json: unreadable"},
		"an entry a byte over":  {func(n string) { write(n, strings.Repeat(" ", maxEntry+1), 0600) }, strconv.Itoa(other) + ".json: big"},
		"an entry at the bound": {func(n string) { write(n, strings.Repeat(" ", maxEntry), 0600) }, strconv.Itoa(other) + ".json: not a JSON object"},
	} {
		n := strconv.Itoa(other) + ".json"
		c.make(n)
		if got := scan(t, home); got.Complete || !slices.Equal(got.Holders, []string{s1}) || !slices.Equal(got.Skipped, []string{c.why}) {
			t.Errorf("%s: %+v", name, got)
		}
		for _, n := range []string{n, "notes.json", "01.json", "10000000.json"} {
			os.Chmod(dir+"/"+n, 0600)
			os.RemoveAll(dir + "/" + n)
		}
	}
}

// Tools that don't work as the script uses them fail the helper; a failed
// read of one file leaves that entry unjudged, even if its start parses.
func TestRegistryScriptTools(t *testing.T) {
	domain, home := hostDomain(t), t.TempDir()
	os.MkdirAll(home+"/.claude/sessions", 0700)
	holder := sleeper(t)
	os.WriteFile(fmt.Sprintf("%s/.claude/sessions/%d.json", home, holder), []byte(file(holder, s1, startOf(t, holder), domain, nil)), 0600)
	real := func(tool string) string {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	count := t.TempDir() + "/calls"
	for name, c := range map[string]struct{ tool, script string }{
		"base64 right, then failing": {"base64", real("base64") + " \"$@\"; exit 1"},
		"head refusing --":           {"head", `case " $* " in *" -- "*) exit 1 ;; esac; exec ` + real("head") + ` "$@"`},
		"base64 failing later":       {"base64", `n=$(cat ` + count + ` 2>/dev/null || echo 0); echo $((n+1)) >` + count + `; [ $n -lt 1 ] || exit 1; exec ` + real("base64") + ` "$@"`},
		"base64 failing on the stat": {"base64", `n=$(cat ` + count + ` 2>/dev/null || echo 0); echo $((n+1)) >` + count + `; [ $n -lt 2 ] || exit 1; exec ` + real("base64") + ` "$@"`},
		"base64 succeeding wrongly":  {"base64", `cat >/dev/null; echo WRONG`},
	} {
		bin := t.TempDir()
		os.Remove(count)
		os.WriteFile(bin+"/"+c.tool, []byte("#!/bin/sh\n"+c.script+"\n"), 0700)
		if out, err := helper(t, home, "PATH="+bin+":/usr/bin:/bin"); err == nil {
			t.Errorf("%s: %q", name, out)
		}
	}
	// head prints the entry, or the process's stat, then fails reading it.
	for file, why := range map[string]string{".json": "unreadable", "/stat": "its process can't be read"} {
		bin := t.TempDir()
		os.WriteFile(bin+"/head", []byte("#!/bin/sh\n"+real("head")+` "$@"; case "$*" in *`+file+`*) exit 1 ;; esac`+"\n"), 0700)
		out, err := helper(t, home, "PATH="+bin+":/usr/bin:/bin")
		if got, err2 := ParseRegistry(out); err != nil || err2 != nil || got.Complete || got.Holders != nil ||
			!slices.Equal(got.Skipped, []string{strconv.Itoa(holder) + ".json: " + why}) {
			t.Errorf("a failed read of %s: %+v %v %v", file, got, err, err2)
		}
	}
}

// Live entries come first: entries that can't hold, or that the helper
// can't read, never push a holder past the bound, in either order.
func TestRegistryScriptOrder(t *testing.T) {
	domain, home := hostDomain(t), t.TempDir()
	dir := home + "/.claude/sessions"
	os.MkdirAll(dir, 0700)
	holder := sleeper(t)
	os.WriteFile(fmt.Sprintf("%s/%d.json", dir, holder), []byte(file(holder, s1, startOf(t, holder), domain, nil)), 0600)
	// Odd names and gone entries before the holder's, more than the bound
	// holds; gone entries after it; and oversized live ones.
	for i, pid := 0, 1000000; i < 4000; pid++ {
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); err != nil {
			os.WriteFile(fmt.Sprintf("%s/%d.json", dir, pid), nil, 0600)
			i++
		}
	}
	for i := range 3000 {
		os.WriteFile(fmt.Sprintf("%s/0a%d.json", dir, i), nil, 0600)
		os.WriteFile(fmt.Sprintf("%s/%d.json", dir, 4194305+i*1000), nil, 0600)
	}
	for range 13 {
		pid := sleeper(t)
		os.WriteFile(fmt.Sprintf("%s/%d.json", dir, pid), bytes.Repeat([]byte(" "), maxEntry+1), 0600)
	}
	out, _ := helper(t, home)
	if got, err := ParseRegistry(out); err != nil || got.Complete || !slices.Equal(got.Holders, []string{s1}) ||
		!strings.HasSuffix(string(out), "\nmore\nend\n") {
		t.Errorf("a holder among %d bytes of others: %+v %v", len(out), got, err)
	}
}

// Past the bound, every line that still fits follows: in filename order, the
// live holders whose lines fit, including a small one after a large one that
// didn't. The expected holders come from each line's length, measured here.
func TestRegistryScriptFill(t *testing.T) {
	domain, home := hostDomain(t), t.TempDir()
	dir := home + "/.claude/sessions"
	os.MkdirAll(dir, 0700)
	empty, _ := helper(t, home)
	size := len(empty) - len("\nend\n")
	var pids []string
	for range 17 {
		pids = append(pids, strconv.Itoa(sleeper(t)))
	}
	slices.Sort(pids) // the script's order
	b64 := func(n int) int { return (n + 2) / 3 * 4 }
	var want []string
	skipped, smallAfter := false, false
	for i, p := range pids {
		pid, _ := strconv.Atoi(p)
		session := fmt.Sprintf("%08x-0000-4000-8000-000000000000", i)
		// Large files of exactly 3,600 bytes, and one small, late in the order.
		f := file(pid, session, startOf(t, pid), domain, map[string]any{"pad": ""})
		if i != 15 {
			f = file(pid, session, startOf(t, pid), domain, map[string]any{"pad": strings.Repeat("p", 3600-len(f))})
		}
		os.WriteFile(dir+"/"+p+".json", []byte(f), 0600)
		st, _ := os.ReadFile("/proc/" + p + "/stat")
		if line := len("\nentry "+p+".json ") + b64(len(f)) + 1 + b64(len(st)); size+line+10 <= RegistryBound {
			size, want, smallAfter = size+line, append(want, session), smallAfter || skipped && i == 15
		} else {
			skipped = true
		}
	}
	if !smallAfter {
		t.Fatalf("the layout doesn't put a small holder after a skipped line: %q", want)
	}
	out, _ := helper(t, home)
	if got, err := ParseRegistry(out); err != nil || got.Complete || !slices.Equal(got.Holders, want) ||
		!strings.HasSuffix(string(out), "\nmore\nend\n") {
		t.Errorf("%d bytes: %+v %v, want %q", len(out), got, err, want)
	}
}

// The helper's own byte count: a last line that fits exactly is printed,
// and one a byte longer becomes "more"; both reports are usable.
func TestRegistryScriptBound(t *testing.T) {
	home := t.TempDir()
	dir := home + "/.claude/sessions"
	os.MkdirAll(dir, 0700)
	empty, _ := helper(t, home)
	head := len(empty) - len("\nend\n") // noclip-registry, domain and dir ok
	// Gone entries: names above the kernel's PID limit are never live.
	for digits := 5; digits <= 6; digits++ {
		last := strings.Repeat("9", digits)
		if _, err := os.Stat("/proc/" + last); err == nil {
			continue
		} else if _, err := os.Stat("/proc/" + last + "9"); err == nil {
			continue
		}
		room := RegistryBound - 10 - head - len("\ngone "+last+".json")
		// Lines of 17 bytes for six-digit names, and 18 for seven.
		k := 0
		for (room-17*k)%18 != 0 {
			k++
		}
		for pid, n := 100000, k; n > 0; pid++ {
			if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); err != nil {
				os.WriteFile(fmt.Sprintf("%s/%d.json", dir, pid), nil, 0600)
				n--
			}
		}
		for i := range (room - 17*k) / 18 {
			os.WriteFile(fmt.Sprintf("%s/%d.json", dir, 5000000+i), nil, 0600)
		}
		os.WriteFile(dir+"/"+last+".json", nil, 0600)
		out, _ := helper(t, home)
		if r, err := ParseRegistry(out); err != nil || !r.Complete || len(out) != RegistryBound-5 {
			t.Errorf("a line that fits exactly: %d bytes, %+v %v", len(out), r, err)
		}
		os.Remove(dir + "/" + last + ".json")
		os.WriteFile(dir+"/"+last+"9.json", nil, 0600)
		out, _ = helper(t, home)
		if r, err := ParseRegistry(out); err != nil || r.Complete || !strings.HasSuffix(string(out), "\nmore\nend\n") {
			t.Errorf("a line a byte over: %d bytes, %+v %v", len(out), r, err)
		}
		return
	}
	t.Fatal("no layout fits")
}
