package main

// `noclip-msg present` shows the user a change: a diff from standard input, a jj revision or
// two files, which is made here, where the agent is. The hub opens
// nothing of the agent's (docs/design/agent-messages.md).

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/msgwire"
)

type presentation struct {
	files []string
	rev   string
}

func (p *presentation) parse(q *msgwire.Request, args []string) error {
	f := flag.NewFlagSet("present", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.Func("jj", "", func(s string) error {
		if p.rev != "" || strings.TrimSpace(s) == "" {
			return errors.New("give --jj once with one revision")
		}
		p.rev = s
		return nil
	})
	f.StringVar(&q.Title, "title", "", "")
	f.StringVar(&q.Change, "change", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	switch {
	case p.rev != "" && f.NArg() != 0:
		return errors.New("give --jj REV or two files, not both")
	case f.NArg() != 0 && f.NArg() != 2:
		return errors.New("present takes two files, the old one and the new one, after --title and --change, or a diff on standard input")
	case strings.TrimSpace(q.Title) == "" && (q.Change == "" || q.Title != ""):
		return errors.New("present needs --title, or --change with the ID of a change to add to")
	case !utf8.ValidString(q.Title) || utf8.RuneCountInString(q.Title) > msgwire.MaxTitle || strings.ContainsFunc(q.Title, unicode.IsControl):
		return fmt.Errorf("a title is one line of at most %d characters", msgwire.MaxTitle)
	}
	p.files = f.Args()
	return nil
}

func (p presentation) diff(q *msgwire.Request, stdin io.Reader) ([]byte, error) {
	if p.rev != "" {
		return jjDiff(q, p.rev)
	}
	files := p.files
	if len(files) == 0 {
		b, err := io.ReadAll(io.LimitReader(stdin, msgwire.MaxDiff+1))
		if err != nil {
			return nil, fmt.Errorf("can't read standard input: %w", err)
		}
		return checked(b)
	}
	for _, name := range files {
		if !utf8.ValidString(name) || strings.ContainsAny(name, "\n\r\t") || strings.HasPrefix(name, `"`) {
			return nil, errors.New("diff cannot label that file unambiguously")
		}
		if s, err := os.Stat(name); err != nil {
			return nil, err
		} else if s.IsDir() {
			return nil, fmt.Errorf("%s is a folder: present takes two files, or a diff on standard input", name)
		}
	}
	// The labels are the names as given, so that the agent finds them again in a comment. They
	// keep the files' times out, which would make every run differ.
	c := exec.Command("diff", "-u", "--label", files[0], "--label", files[1], "--", files[0], files[1])
	// In English, as the hub reads what it says of binary files.
	c.Env = append(os.Environ(), "LC_ALL=C")
	return output(c, true)
}

// Resolve once, including the working copy snapshot. Even if @ moves
// before the diff, the saved IDs still describe the displayed patch.
func jjDiff(q *msgwire.Request, rev string) ([]byte, error) {
	const template = `commit_id ++ " " ++ change_id ++ " " ++ parents.map(|p| p.commit_id()).join(" ") ++ "\n"`
	b, err := output(exec.Command("jj", "--no-pager", "--color", "never", "log", "--no-graph", "--limit", "2", "-r", rev, "-T", template), false)
	if err != nil {
		return nil, err
	}
	line := strings.TrimSuffix(string(b), "\n")
	fields := strings.Fields(line)
	if len(fields) < 2 || strings.Contains(line, "\n") {
		return nil, errors.New("--jj needs exactly one revision")
	}
	j := &msgwire.JJ{Commit: fields[0], Change: fields[1], Parents: fields[2:]}
	if !j.Valid() {
		return nil, errors.New("can't read the revision IDs from jj")
	}
	if err := checkJJNames(j.Commit); err != nil {
		return nil, err
	}
	q.JJ = j
	b, err = output(exec.Command("jj", "--no-pager", "--color", "never", "--ignore-working-copy", "diff", "--git", "-r", j.Commit), false)
	if err == nil && len(bytes.TrimSpace(b)) == 0 {
		return nil, errors.New("that jj revision has no changes to present")
	}
	return b, err
}

// jj diff --git prints newlines literally, so reading that output
// alone cannot tell a file name from the next file's header. Include
// both sides of renames, using the same pinned commit as the diff.
func checkJJNames(commit string) error {
	const names = `json(self.diff().files().map(|f| stringify(f.source().path()))) ++ "\n" ++ json(self.diff().files().map(|f| stringify(f.target().path())))`
	b, err := output(exec.Command("jj", "--no-pager", "--color", "never", "--ignore-working-copy", "log", "--no-graph", "-r", commit, "-T", names), false)
	if err != nil {
		return err
	}
	src, dst, ok := bytes.Cut(b, []byte("\n"))
	if !ok {
		return errors.New("can't read the file names from jj")
	}
	for _, side := range [][]byte{src, dst} {
		var paths []string
		if json.Unmarshal(side, &paths) != nil || paths == nil {
			return errors.New("can't read the file names from jj")
		}
		for _, path := range paths {
			if strings.ContainsFunc(path, unicode.IsControl) {
				return errors.New("a file name contains a control character that jj diff cannot quote")
			}
		}
	}
	return nil
}

// GNU diff exits with 1 for differences. jj exits with 0.
func output(c *exec.Cmd, gnu bool) ([]byte, error) {
	name := c.Args[0]
	var said strings.Builder
	c.Stderr = &said
	out, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		return nil, fmt.Errorf("can't run %s: %w. Pipe a diff to present instead", name, err)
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

	var exit *exec.ExitError
	err = c.Wait()
	if err == nil && !gnu {
		return b, nil
	}
	if err == nil {
		return nil, errors.New("the two files don't differ")
	} else if !gnu || !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return nil, fmt.Errorf("%s failed: %s", name, cmp.Or(strings.TrimSpace(said.String()), err.Error()))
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
	files := "files"
	if a.Files == 1 {
		files = "file"
	}
	// The hub finds this line in the step's output, to put the card below it.
	fmt.Fprintf(w, "Presented change %s, revision %d (%d %s, +%d \u2212%d). The user can open it under Changes. "+
		"For a new version, present again with --change %s.\n", a.Change, a.Revision, a.Files, files, a.Added, a.Removed, a.Change)
	switch {
	case len(a.Others) == 0:
	case len(a.Others) == 1:
		fmt.Fprintf(w, "Revision %d is another agent's.\n", a.Others[0])
	case a.Several:
		fmt.Fprintf(w, "Revisions %s are other agents'.\n", listed(a.Others))
	default:
		fmt.Fprintf(w, "Revisions %s are another agent's.\n", listed(a.Others))
	}
}

// listed is at least two rising numbers in words: 1–3, 5 and 7.
func listed(numbers []int) string {
	var parts []string
	for i := 0; i < len(numbers); {
		end := i
		for end+1 < len(numbers) && numbers[end+1] == numbers[end]+1 {
			end++
		}
		if end < i+2 { // two in a row are named each
			parts = append(parts, strconv.Itoa(numbers[i]))
			i++
			continue
		}
		parts = append(parts, fmt.Sprintf("%d–%d", numbers[i], numbers[end]))
		i = end + 1
	}
	last := len(parts) - 1
	if last == 0 {
		return parts[0]
	}
	return strings.Join(parts[:last], ", ") + " and " + parts[last]
}
