package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/afq984/noclip/internal/msgwire"
)

const waitHelp = `noclip-api wait [--all] [--timeout SEC] RECEIPT... [--json]

Get receipts from start --json or send --json. Wait for any of up to 64
turns to settle, or every turn with --all. The default has no timeout.
Use --timeout 0 to check once. A timeout prints the last observations and
exits 124. Waiting never cancels work.
A kept message waits for the receiver to resume. Do not resend it.
Use --timeout if the receiver may stay stopped.
`

type waitOptions struct {
	all     bool
	timeout time.Duration
}

// operands allows options on either side of the IDs.
func operands(f *flag.FlagSet, args []string) (ids []string, err error) {
	for len(args) > 0 {
		if err = f.Parse(args); err != nil {
			return nil, err
		}
		if f.NArg() == 0 {
			break
		}
		ids = append(ids, f.Arg(0))
		args = f.Args()[1:]
	}
	return ids, nil
}

func (w *waitOptions) parse(q *msgwire.Request, args []string) (bool, error) {
	f := flag.NewFlagSet("wait", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	asJSON := f.Bool("json", false, "")
	f.BoolVar(&w.all, "all", false, "")
	w.timeout = -1
	f.Func("timeout", "", func(s string) error {
		seconds, err := strconv.ParseUint(s, 10, 32)
		if err != nil {
			return errors.New("expected whole seconds")
		}
		w.timeout = time.Duration(seconds) * time.Second
		return nil
	})
	ids, err := operands(f, args)
	if err != nil {
		return false, err
	}
	if len(ids) == 0 || len(ids) > msgwire.MaxReceipts {
		return false, fmt.Errorf("wait needs 1 to %d receipts", msgwire.MaxReceipts)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || len(id) > 128 || seen[id] {
			return false, errors.New("invalid or duplicate receipt")
		}
		seen[id] = true
	}
	q.Receipts = ids
	return *asJSON, nil
}

const timedOut = 124

func (w waitOptions) poll(socket string, line []byte, ids []string, out, errs io.Writer, asJSON bool, t timing) int {
	deadline := time.Now().Add(w.timeout)
	last := make([]msgwire.Turn, len(ids))
	for i, id := range ids {
		last[i] = msgwire.Turn{Receipt: id, State: "unknown"}
	}
	code := timedOut
	for pause := t.pause; ; pause = min(2*pause, 2*time.Second) {
		now := time.Now()
		until := now.Add(min(t.reply, 10*time.Second))
		final := w.timeout >= 0 && !now.Before(deadline)
		switch {
		case w.timeout == 0:
			until = now.Add(min(t.reply, time.Second))
		case final:
			// Take one last snapshot after the backoff reaches the deadline.
			until = now.Add(min(t.reply, 100*time.Millisecond))
		case w.timeout > 0 && deadline.Before(until):
			until = deadline
		}
		a, _, err := exchange(socket, line, until)
		if err == nil && a.OK {
			if len(a.Turns) != len(ids) {
				fmt.Fprintln(errs, "noclip-api: incomplete wait answer")
				return refused
			}
			count := 0
			for i, row := range a.Turns {
				if row.Receipt != ids[i] || row.State == "" {
					fmt.Fprintln(errs, "noclip-api: invalid wait answer")
					return refused
				}
				if row.Settled {
					count++
				}
			}
			last = a.Turns
			if count == len(ids) || !w.all && count > 0 {
				code = done
				break
			}
		} else if err == nil && a.Error != msgwire.Busy && a.Error != msgwire.Unknown {
			if asJSON {
				writeJSON(out, a)
			}
			fmt.Fprintln(errs, "noclip-api:", a.Message)
			return refused
		}
		if final {
			break
		}
		delay := pause
		if w.timeout > 0 {
			delay = min(delay, time.Until(deadline))
		}
		time.Sleep(delay)
	}
	if asJSON {
		if err := writeJSON(out, struct {
			Turns    []msgwire.Turn `json:"turns"`
			TimedOut bool           `json:"timedOut"`
		}{last, code == timedOut}); err != nil {
			fmt.Fprintln(errs, "noclip-api:", err)
			return refused
		}
	} else {
		for _, row := range last {
			detail := ""
			if row.Detail != "" {
				detail = fmt.Sprintf("  %q", row.Detail)
			}
			fmt.Fprintf(out, "%s  %s  %s  %s%s\n", row.Receipt, row.State, row.Agent, row.Name, detail)
		}
	}
	return code
}
