package main

// `noclip-msg present` shows the user a change: a diff from standard input, or
// that of two files, which is made here, where the agent is. The hub opens
// nothing of the agent's (docs/design/agent-messages.md).

import (
	"bytes"
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/msgwire"
)

func parsePresent(q *msgwire.Request, args []string) ([]string, error) {
	f := flag.NewFlagSet("present", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&q.Title, "title", "", "")
	f.StringVar(&q.Change, "change", "", "")
	if err := f.Parse(args); err != nil {
		return nil, err
	}
	switch {
	case f.NArg() != 0 && f.NArg() != 2:
		return nil, errors.New("present takes two files, the old one and the new one, after --title and --change, or a diff on standard input")
	case q.Title == "" && q.Change == "":
		return nil, errors.New("present needs --title, or --change with the ID of a change to add to")
	case !utf8.ValidString(q.Title) || utf8.RuneCountInString(q.Title) > msgwire.MaxTitle || strings.ContainsFunc(q.Title, unicode.IsControl):
		return nil, fmt.Errorf("a title is one line of at most %d characters", msgwire.MaxTitle)
	}
	return f.Args(), nil
}

// diff is what to present: standard input as it is, or what diff(1) says of the
// two files.
func diff(files []string, stdin io.Reader) ([]byte, error) {
	if len(files) == 0 {
		b, err := io.ReadAll(io.LimitReader(stdin, msgwire.MaxDiff+1))
		if err != nil {
			return nil, fmt.Errorf("can't read standard input: %w", err)
		}
		return checked(b)
	}
	for _, name := range files {
		if s, err := os.Stat(name); err != nil {
			return nil, err
		} else if s.IsDir() {
			return nil, fmt.Errorf("%s is a folder: present takes two files, or a diff on standard input", name)
		}
	}
	// The labels keep the files' times out, which would make every run differ.
	c := exec.Command("diff", "-u", "--label", files[0], "--label", files[1], "--", files[0], files[1])
	// In English, as the hub reads what it says of binary files.
	c.Env = append(os.Environ(), "LC_ALL=C")
	var said strings.Builder
	c.Stderr = &said
	out, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		return nil, fmt.Errorf("can't run diff: %w. Pipe a diff to present instead", err)
	}
	b, err := io.ReadAll(io.LimitReader(out, msgwire.MaxDiff+1))
	if err != nil || len(b) > msgwire.MaxDiff {
		c.Process.Kill()
		c.Wait()
		if err != nil {
			return nil, fmt.Errorf("can't read what diff says: %w", err)
		}
		return checked(b)
	}
	// diff ends with 1 where the files differ, and with 2 on trouble.
	var exit *exec.ExitError
	if err := c.Wait(); err == nil {
		return nil, errors.New("the two files don't differ")
	} else if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return nil, fmt.Errorf("diff failed: %s", cmp.Or(strings.TrimSpace(said.String()), err.Error()))
	}
	return checked(b)
}

func checked(b []byte) ([]byte, error) {
	switch {
	case len(b) > msgwire.MaxDiff:
		return nil, fmt.Errorf("the diff is over %d bytes: leave out generated files, or present it in parts", msgwire.MaxDiff)
	case len(bytes.TrimSpace(b)) == 0:
		return nil, errors.New("there's no difference to present: standard input is empty")
	}
	return b, nil
}

func reportPresented(w io.Writer, a msgwire.Answer) {
	if a.Same {
		fmt.Fprintf(w, "Same as revision %d; nothing new to show.\n", a.Revision)
		return
	}
	files := "files"
	if a.Files == 1 {
		files = "file"
	}
	// The hub finds this line in the step's output, to put the card below it.
	fmt.Fprintf(w, "Presented change %s, revision %d (%d %s, +%d \u2212%d). The user can open it in this conversation. "+
		"For a new version, present again with --change %s.\n", a.Change, a.Revision, a.Files, files, a.Added, a.Removed, a.Change)
}
