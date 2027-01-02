package codex

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/testbin"
)

// suggestHome is a home whose Codex is a script, and says with what and how often that was run.
func suggestHome(t *testing.T) (home string, put func(script string), runs func() []string) {
	t.Helper()
	home = t.TempDir()
	command, log := filepath.Join(home, ".local/bin/codex"), filepath.Join(home, "runs")
	must(t, os.MkdirAll(filepath.Dir(command), 0700))
	put = func(script string) {
		t.Helper()
		// Another file in its place, as an update of Codex makes.
		must(t, os.WriteFile(command+".new", []byte("#!/bin/sh\necho \"$* in $HOME\" >>"+log+"\n"+script+"\n"), 0700))
		must(t, os.Rename(command+".new", command))
	}
	return home, put, func() []string {
		all, err := os.ReadFile(log)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(all), "\n"), "\n")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestWithoutSuggest(t *testing.T) {
	for where, place := range map[string]func(string) ops.Place{"host": ops.Host, "box": at} {
		t.Run(where, func(t *testing.T) {
			home, put, runs := suggestHome(t)
			ask := func(had Suggest, noOff bool, n int) Suggest {
				t.Helper()
				got, err := WithoutSuggest.At(t.Context(), place(home), had)
				if err != nil || got.File == "" || got.NoOff != noOff || len(runs()) != n {
					t.Fatalf("%+v, %v, after the runs %q", got, err, runs())
				}
				return got
			}
			put("echo list")
			first := ask(Suggest{}, false, 1)
			words, own, _ := strings.Cut(runs()[0], " in ")
			if words != "--disable tool_suggest features list" || own == home || own == "" {
				t.Errorf("ran %q", runs()[0])
			}
			if _, err := os.Stat(own); !errors.Is(err, os.ErrNotExist) {
				t.Error("left its folder:", err)
			}
			if ask(first, false, 1) != first {
				t.Error("the same Codex is another")
			}
			put("echo 'Unknown feature flag: tool_suggest' >&2; exit 1")
			second := ask(first, true, 2)
			if second.File == first.File || ask(second, true, 2) != second {
				t.Errorf("%+v, then %+v", first, second)
			}
			put("")
			ask(second, false, 3)
		})
	}
}

// What can't be told now is an error, which nobody keeps, and is asked again.
func TestWithoutSuggestUntold(t *testing.T) {
	was := suggestWait
	t.Cleanup(func() { suggestWait = was })
	suggestWait = 300 * time.Millisecond
	home, put, _ := suggestHome(t)
	fails := func(what string) {
		t.Helper()
		start := time.Now()
		if got, err := WithoutSuggest.At(t.Context(), ops.Host(home), Suggest{}); err == nil || got != (Suggest{}) {
			t.Errorf("%s: %+v, %v", what, got, err)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s: took %v", what, took)
		}
	}
	fails("no Codex")
	put("sleep 60 & sleep 60")
	fails("one that doesn't answer")
	put("kill -9 $$")
	fails("one that is killed")
	put("mv " + home + "/.local/bin/codex " + home + "/old; echo >" + home + "/.local/bin/codex")
	fails("one that is replaced meanwhile")
	must(t, os.WriteFile(filepath.Join(home, ".local/bin/codex"), []byte("no program"), 0600))
	fails("one that can't run")
	put("")
	if got, err := WithoutSuggest.At(t.Context(), ops.Host(home), Suggest{}); err != nil || got.File == "" || got.NoOff {
		t.Errorf("after all: %+v, %v", got, err)
	}
}

// The pinned Codex knows the feature, and its server starts without it. Its server ends if it's
// told to turn off what it doesn't know, which is why the hub asks first, and so does the list.
func TestRealCodexWithoutSuggest(t *testing.T) {
	home := t.TempDir()
	command := filepath.Join(home, ".local/bin/codex")
	must(t, errors.Join(os.MkdirAll(filepath.Dir(command), 0700), os.Symlink(testbin.RequireBinary(t, "NOCLIP_CODEX_BIN"), command)))
	got, err := WithoutSuggest.At(t.Context(), at(home), Suggest{})
	if err != nil || got.File == "" || got.NoOff {
		t.Fatalf("%+v, %v", got, err)
	}
	if left, err := os.ReadDir(home); err != nil || len(left) != 1 {
		t.Errorf("the home has %v, %v", left, err)
	}
	// run gives args to Codex, and returns the first line that it prints.
	run := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, command, args...)
		cmd.Dir, cmd.Env = home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		hello, err := InitializeLine("00000000-0000-4000-8000-000000000001")
		must(t, err)
		cmd.Stdin = strings.NewReader(string(hello.Bytes))
		out, err := cmd.Output()
		line, _, _ := strings.Cut(string(out), "\n")
		return line, err
	}
	for name, known := range map[string]bool{suggest: true, "tool_suggest_no_more": false} {
		c, err := Command(home, Start{Folder: home, FullAccess: true, NoSuggest: true})
		must(t, err)
		for i, arg := range c.Args {
			if arg == suggest {
				c.Args[i] = name
			}
		}
		line, err := run(c.Args[1:]...)
		if (err == nil && strings.Contains(line, `"result"`)) != known {
			t.Errorf("%s: its server said %q, %v", name, line, err)
		}
		if _, err := run("--disable", name, "features", "list"); (err == nil) != known {
			t.Errorf("%s: its list: %v", name, err)
		}
	}
}

func TestCommandWithoutSuggest(t *testing.T) {
	for _, off := range []bool{true, false} {
		for _, thread := range []string{"", "00000000-0000-4000-8000-000000000001"} {
			c, err := Command("/home/u", Start{Folder: "/work", Thread: thread, NoSuggest: off})
			must(t, err)
			if got := strings.Join(c.Args[1:], " "); got != map[bool]string{true: "app-server --stdio --disable tool_suggest", false: "app-server --stdio"}[off] {
				t.Errorf("%v %q: %q", off, thread, got)
			}
		}
	}
}
