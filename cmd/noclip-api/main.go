// Command noclip-api is how an agent that noclip runs starts other agents and
// writes to them. It sends requests to the hub's socket and prints the
// answers. See docs/design/agent-messages.md.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/afq984/noclip/internal/msgwire"
)

const usage = `Start agents, send messages and show changes to the user.

  noclip-api start --name NAME [--harness claude|codex|agy] [--folder DIR] [--model MODEL] [--effort LEVEL] [--key KEY] [--json]
  noclip-api send AGENT-ID|starter [--key KEY] [--json]
  noclip-api wait [--all] [--timeout SEC] RECEIPT... [--json]
  noclip-api rename --name NAME [AGENT-ID]
  noclip-api list [--json]
  noclip-api models [--json]
  noclip-api present --title TITLE [--jj REV | OLD NEW]
  noclip-api present --change ID [--title TITLE] [--jj REV | OLD NEW]

Start and send read up to 64 KiB from standard input. Use --json for a turn receipt.
Run noclip-api start --help or noclip-api present --help for details.
`

const startHelp = `Start a new agent with its first message from standard input.

  noclip-api start --name NAME [--harness claude|codex|agy] [--folder DIR] [--model MODEL] [--effort LEVEL] [--key KEY] [--json]

Use --json for a receipt and reuse --key with identical input to retry.
Omitted options inherit from you where allowed (the same harness, folder and
chosen model; for Codex and Antigravity, the chosen effort too). When picking
another harness, its own default model applies unless --model is given.
Run noclip-api models to see offered harnesses, models and efforts.
`

const presentHelp = `Show a change to the user under Changes.

  noclip-api present --title TITLE [--jj REV | OLD NEW]
  noclip-api present --change ID [--title TITLE] [--jj REV | OLD NEW]

Give one jj revision, two files in old then new order, or a unified diff
on standard input. Use --change ID to add a revision to an existing change.

  noclip-api present --title "Fix retries" --jj @
  noclip-api present --title "Update defaults" old.toml new.toml
  git diff | noclip-api present --title "Add tests"
  noclip-api present --change c7 --jj @
`

// Exit codes.
const (
	done = iota
	refused
	misused
	unreached // nothing was saved
	unsure    // it may be saved
)

// timing is how long the command tries: patience for the whole, reply for one
// attempt's answer, pause between attempts.
type timing struct{ patience, reply, pause time.Duration }

var normal = timing{60 * time.Second, 15 * time.Second, 500 * time.Millisecond}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv, normal))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string, t timing) int {
	fail := func(code int, format string, a ...any) int {
		fmt.Fprintf(stderr, "noclip-api: "+format+"\n", a...)
		return code
	}
	if len(args) == 1 && args[0] == "--help" {
		fmt.Fprint(stdout, usage)
		return done
	}
	if len(args) == 2 && args[0] == "start" && args[1] == "--help" {
		fmt.Fprint(stdout, startHelp)
		return done
	}
	if len(args) == 2 && args[0] == "present" && args[1] == "--help" {
		fmt.Fprint(stdout, presentHelp)
		return done
	}
	if len(args) == 2 && args[1] == "--help" {
		switch args[0] {
		case "wait":
			fmt.Fprint(stdout, waitHelp)
			return done
		case "send":
			fmt.Fprintln(stdout, "noclip-api send AGENT-ID|starter [--key KEY] [--json]\nRead up to 64 KiB from standard input. Use --json for a receipt and reuse --key with identical input to retry.")
			return done
		}
	}
	var wait waitOptions
	q, input, asJSON, err := parse(args, &wait)
	if err != nil {
		return fail(misused, "%v\n%s", err, usage)
	}
	explicitKey := q.Key != ""
	socket := getenv(msgwire.SocketEnv)
	q.V, q.Token = msgwire.Version, getenv(msgwire.TokenEnv)
	if asJSON && (q.Op == "start" || q.Op == "send") {
		q.V = msgwire.ReceiptVersion
	} else if q.Op == "start" && q.Effort != "" {
		q.V = msgwire.EffortVersion
	}
	if socket == "" || q.Token == "" {
		return fail(misused, "messages between agents aren't available here (%s and %s aren't set). Nothing was sent. "+
			"If this agent started before noclip was updated, the user can stop and resume it, and then this works.",
			msgwire.SocketEnv, msgwire.TokenEnv)
	}
	switch q.Op {
	case "start", "send":
		q.Text, err = text(stdin)
		if q.Key == "" {
			q.Key = rand.Text()
		}
	case "present":
		q.Diff, err = input.diff(&q, stdin)
		q.Key = rand.Text()
	}
	if err != nil {
		return fail(misused, "%v. Nothing was sent.", err)
	}
	var line bytes.Buffer
	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(q); err != nil || line.Len() > msgwire.MaxRequest {
		return fail(misused, "the request is too long. Nothing was sent.")
	}

	if q.Op == "wait" {
		return wait.poll(socket, line.Bytes(), q.Receipts, stdout, stderr, asJSON, t)
	}
	readOnly := q.Op == "list" || q.Op == "models"
	var maybe bool // an attempt may have been saved
	var last error
	for deadline := time.Now().Add(t.patience); ; {
		// Also an attempt that starts late gets its whole time: cut short, it
		// would leave a saved message in doubt.
		a, sent, err := exchange(socket, line.Bytes(), time.Now().Add(t.reply))
		switch {
		case err != nil:
			last, maybe = err, maybe || sent
		case a.OK:
			if err := report(stdout, q, a, asJSON); err != nil {
				return fail(refused, "can't write output: %v", err)
			}
			return done
		case a.Error == msgwire.Busy:
			last = errors.New(a.Message)
		case a.Error == msgwire.Unknown:
			last, maybe = errors.New(a.Message), true
		case explicitKey && (a.Error == msgwire.BadToken || beforeKeyLookup(a)):
			return fail(unsure, "The retry was refused (%s) %s", a.Message, priorSave)
		case maybe && !readOnly && a.Error == msgwire.BadToken:
			// Who asks is checked before the key, so this doesn't say
			// what became of the earlier attempt.
			return fail(unsure, "%s\n%s", a.Message, mayBeSaved(q, explicitKey))
		case maybe && !readOnly && (q.V != msgwire.Version || len(q.Text) > 16<<10) && beforeKeyLookup(a):
			// An older hub after a rollback rejects newer versions or a large prompt before looking up the key,
			// so qualify its refusal instead of printing "Nothing was sent." bare.
			return fail(unsure, "the retry was refused (%s)\n%s", a.Message, mayBeSaved(q, explicitKey))
		default:
			if asJSON && !readOnly {
				if err := writeJSON(stdout, a); err != nil {
					return fail(refused, "can't write output: %v", err)
				}
			}
			return fail(refused, "%s", a.Message)
		}
		if time.Now().Add(t.pause).After(deadline) {
			break
		}
		time.Sleep(t.pause)
	}
	if maybe && !readOnly {
		return fail(unsure, "no answer from noclip (%v). %s", last, mayBeSaved(q, explicitKey))
	}
	if explicitKey {
		return fail(unsure, "No answer from noclip (%v). %s", last, priorSave)
	}
	return fail(unreached, "noclip didn't answer for %s (%v). Nothing was saved. Try again later, or end your turn and tell the user.",
		t.patience, last)
}

func beforeKeyLookup(a msgwire.Answer) bool {
	return a.Error == "bad_request" && (a.Message == msgwire.Unreadable || a.Message == msgwire.InvalidMessage)
}

const priorSave = "This attempt saved nothing. An earlier request with this key may have been saved. Retry with the same --key and identical input."

func mayBeSaved(q msgwire.Request, explicitKey bool) string {
	if explicitKey {
		return "This attempt or an earlier one with this key may have been saved. Retry with the same --key and identical input."
	}
	op := q.Op
	if op == "present" {
		kind := "change"
		if q.Change != "" {
			kind = "revision"
		}
		return "Ask the user to check Changes before presenting again. A new command creates another " + kind + "."
	}
	if op == "rename" {
		return "The name may have changed: running the command again does no harm."
	}
	if op == "start" {
		return "The agent may have started: look with `noclip-api list` before you start it again."
	}
	return "The message may have been saved. If it matters, send it again and say that it may come twice."
}

// parse reads the arguments into a request. Only present has a choice of input.
func parse(args []string, wait *waitOptions) (q msgwire.Request, input presentation, asJSON bool, err error) {
	if len(args) == 0 {
		return q, input, false, errors.New("no command")
	}
	q.Op, args = args[0], args[1:]
	if q.Op == "wait" {
		asJSON, err = wait.parse(&q, args)
		return
	}
	if q.Op == "present" {
		err = input.parse(&q, args)
		return q, input, false, err
	}
	q, asJSON, err = parseMessage(q, args)
	return q, input, asJSON, err
}

func parseMessage(q msgwire.Request, args []string) (msgwire.Request, bool, error) {
	var asJSON bool
	switch q.Op {
	case "start", "send":
		f := flag.NewFlagSet(q.Op, flag.ContinueOnError)
		f.BoolVar(&asJSON, "json", false, "")
		f.Func("key", "", func(key string) error {
			if key == "" || len(key) > 64 || strings.Trim(key, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-") != "" {
				return errors.New("invalid key")
			}
			q.Key = key
			return nil
		})
		f.SetOutput(io.Discard)
		if q.Op == "send" {
			ids, err := operands(f, args)
			if err != nil {
				return q, false, err
			}
			if len(ids) != 1 || ids[0] == "" || ids[0][0] == '-' {
				return q, false, errors.New("send takes one agent ID or starter")
			}
			q.To = ids[0]
			break
		}
		f.StringVar(&q.Name, "name", "", "")
		f.StringVar(&q.Harness, "harness", "", "")
		f.StringVar(&q.Folder, "folder", "", "")
		f.StringVar(&q.Model, "model", "", "")
		f.Func("effort", "", func(s string) error {
			if strings.TrimSpace(s) == "" {
				return errors.New("--effort needs a level")
			}
			q.Effort = s
			return nil
		})
		if err := f.Parse(args); err != nil {
			return q, false, err
		}
		if f.NArg() != 0 {
			return q, false, fmt.Errorf("unexpected %q: the message goes on standard input", f.Arg(0))
		}
		if !validName(q.Name) {
			return q, false, fmt.Errorf("start needs --name, of at most %d bytes and no control characters", msgwire.MaxName)
		}
		if q.Folder != "" {
			folder, err := filepath.Abs(q.Folder)
			if err != nil {
				return q, false, err
			}
			q.Folder = folder
		}
	case "rename":
		f := flag.NewFlagSet("rename", flag.ContinueOnError)
		f.SetOutput(io.Discard)
		f.StringVar(&q.Name, "name", "", "")
		if err := f.Parse(args); err != nil {
			return q, false, err
		}
		if f.NArg() > 1 || f.NArg() == 1 && (f.Arg(0) == "" || f.Arg(0)[0] == '-') {
			return q, false, errors.New("rename takes --name, then an agent's ID if it isn't you")
		}
		q.To = f.Arg(0)
		if !validName(q.Name) {
			return q, false, fmt.Errorf("rename needs --name, of at most %d bytes and no control characters", msgwire.MaxName)
		}
	case "list", "models":
		f := flag.NewFlagSet(q.Op, flag.ContinueOnError)
		f.SetOutput(io.Discard)
		f.BoolVar(&asJSON, "json", false, "")
		if err := f.Parse(args); err != nil {
			return q, false, err
		}
		if f.NArg() != 0 {
			return q, false, fmt.Errorf("%s takes no arguments", q.Op)
		}
	default:
		return q, false, fmt.Errorf("unknown command %q", q.Op)
	}
	return q, asJSON, nil
}

// validName is what the command refuses itself; the hub checks the rest.
func validName(name string) bool {
	return name != "" && len(name) <= msgwire.MaxName && utf8.ValidString(name) && !strings.ContainsFunc(name, unicode.IsControl)
}

// text reads the message, without the newline that ends a heredoc.
func text(r io.Reader) (string, error) {
	const over = msgwire.MaxText + 2 // the newline, and one byte that shows more
	b, err := io.ReadAll(io.LimitReader(r, over))
	if err != nil {
		return "", fmt.Errorf("can't read standard input: %w", err)
	}
	full := len(b) == over
	b = bytes.TrimSuffix(b, []byte("\n"))
	switch {
	case full || len(b) > msgwire.MaxText:
		return "", fmt.Errorf("the message is over %d bytes: write it to a file and send the file's path", msgwire.MaxText)
	case !utf8.Valid(b):
		return "", errors.New("the message isn't UTF-8 text")
	case len(bytes.TrimSpace(b)) == 0:
		return "", errors.New("no message on standard input")
	}
	return string(b), nil
}

// exchange is one attempt. sent says the hub may have the whole request.
func exchange(socket string, line []byte, until time.Time) (a msgwire.Answer, sent bool, err error) {
	// Through the opened folder, so that no path is too long for a socket.
	dir, err := os.Open(filepath.Dir(socket))
	if err != nil {
		return a, false, err
	}
	defer dir.Close()
	d := net.Dialer{Deadline: until}
	c, err := d.Dial("unix", fmt.Sprintf("/proc/self/fd/%d/%s", dir.Fd(), filepath.Base(socket)))
	if err != nil {
		return a, false, err
	}
	defer c.Close()
	if err := c.SetDeadline(until); err != nil {
		return a, false, err
	}
	// The newline comes last, so a failed write leaves no request to act on.
	if _, err := c.Write(line); err != nil {
		return a, false, err
	}
	b, err := bufio.NewReader(io.LimitReader(c, msgwire.MaxAnswer)).ReadBytes('\n')
	if err != nil {
		return a, true, fmt.Errorf("no whole answer: %w", err)
	}
	if err := json.Unmarshal(b, &a); err != nil || !a.OK && a.Error == "" {
		return a, true, errors.New("an answer that can't be read")
	}
	return a, true, nil
}

func report(w io.Writer, q msgwire.Request, a msgwire.Answer, asJSON bool) error {
	if asJSON && (q.Op == "start" || q.Op == "send") {
		return writeJSON(w, a)
	}
	name := a.Name
	switch q.Op {
	case "present":
		reportPresented(w, a)
	case "start":
		if name == "" {
			name = q.Name
		}
		fmt.Fprintf(w, "Started %s (%s). You'll get its last message when its turn ends.\n", name, a.Agent)
	case "send":
		if name == "" {
			name = a.Agent
		}
		fmt.Fprintf(w, "Saved for %s. It goes in as soon as it can.\n", name)
	case "rename":
		who := "You're"
		if q.To != "" {
			who = q.To + " is"
		}
		fmt.Fprintf(w, "%s now called %s.\n", who, name)
	case "models":
		if asJSON {
			return reportModelsJSON(w, a)
		}
		reportModels(w, a)
	default:
		if asJSON {
			return reportListJSON(w, a)
		}
		if len(a.Agents) == 0 && a.More == 0 {
			fmt.Fprintln(w, "You haven't started any agent.")
		}
		for _, g := range a.Agents {
			since := ""
			if g.Since > 0 {
				since = " for " + max(time.Since(time.UnixMilli(g.Since)), 0).Round(time.Second).String()
			}
			fmt.Fprintf(w, "%s  %s  %s%s\n", g.Agent, g.Name, g.State, since)
		}
		if a.More > 0 {
			fmt.Fprintf(w, "%d older ones aren't shown.\n", a.More)
		}
	}
	return nil
}

type listJSON struct {
	Agents []listAgentJSON `json:"agents"`
	More   int             `json:"more,omitempty"`
}

type listAgentJSON struct {
	Agent      string `json:"agent"`
	Name       string `json:"name"`
	Harness    string `json:"harness,omitempty"`
	State      string `json:"state"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	Since      int64  `json:"since,omitempty"`
	Duration   string `json:"duration,omitempty"`
	DurationMs *int64 `json:"durationMs,omitempty"`
}

func reportListJSON(w io.Writer, a msgwire.Answer) error {
	now := time.Now()
	out := listJSON{Agents: make([]listAgentJSON, 0, len(a.Agents)), More: a.More}
	for _, g := range a.Agents {
		row := listAgentJSON{
			Agent:   g.Agent,
			Name:    g.Name,
			Harness: g.Harness,
			State:   g.State,
			Model:   g.Model,
			Effort:  g.Effort,
		}
		if g.Since > 0 {
			d := max(now.Sub(time.UnixMilli(g.Since)), 0)
			ms := d.Milliseconds()
			row.Since = g.Since
			row.Duration = d.Round(time.Second).String()
			row.DurationMs = &ms
		}
		out.Agents = append(out.Agents, row)
	}
	return writeJSON(w, out)
}

func reportModelsJSON(w io.Writer, a msgwire.Answer) error {
	harnesses := make([]msgwire.Harness, len(a.Harnesses))
	for i, h := range a.Harnesses {
		if h.Models == nil {
			h.Models = []msgwire.Model{}
		}
		harnesses[i] = h
	}
	return writeJSON(w, struct {
		Harnesses []msgwire.Harness `json:"harnesses"`
	}{Harnesses: harnesses})
}

func reportModels(w io.Writer, a msgwire.Answer) {
	if len(a.Harnesses) == 0 {
		fmt.Fprintln(w, "No harnesses are offered here.")
		return
	}
	for i, h := range a.Harnesses {
		if i > 0 {
			fmt.Fprintln(w)
		}
		if h.Name != "" && h.Name != h.Harness {
			fmt.Fprintf(w, "%s (%s)\n", h.Harness, h.Name)
		} else {
			fmt.Fprintf(w, "%s\n", h.Harness)
		}
		if len(h.Models) == 0 {
			fmt.Fprintln(w, "  (no saved model list)")
			continue
		}
		for _, m := range h.Models {
			fmt.Fprintf(w, "  %s", m.Value)
			if m.Name != "" && m.Name != m.Value {
				fmt.Fprintf(w, "  %s", m.Name)
			}
			if len(m.Efforts) > 0 {
				efforts := make([]string, len(m.Efforts))
				for j, e := range m.Efforts {
					if e == m.DefaultEffort {
						efforts[j] = e + " (default)"
					} else {
						efforts[j] = e
					}
				}
				fmt.Fprintf(w, "  efforts: %s", strings.Join(efforts, ", "))
			}
			fmt.Fprintln(w)
		}
	}
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}
