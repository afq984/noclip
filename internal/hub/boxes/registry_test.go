package boxes

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

func registryReport(dir string, body ...string) []byte {
	return []byte("noclip-registry 1\ndomain linux::pid:[1]\ndir " + dir + "\n" + strings.Join(append(body, "end"), "\n") + "\n")
}

// heldBy is a report of one live process, PID 7, holding session.
func heldBy(session string) []byte {
	b := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	return registryReport("ok", "entry 7.json "+b(`{"pid":7,"sessionId":"`+session+`","procStart":"100","pidDomain":"linux::pid:[1]"}`)+" "+
		b("7 (claude) S 2 1 1 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 100 0\n"))
}

func registryCommand(t *testing.T, b box) []client.Command {
	cmd, err := claude.RegistryCommand(b.Home)
	check(t, err)
	return []client.Command{cmd}
}

// What the scan makes of a run. runHelper's own tests cover how it reads.
func TestScanRegistry(t *testing.T) {
	held := heldBy(firstLine)
	for name, c := range map[string]struct {
		run    helperRun
		want   holderReport
		err    error
		killed []int
	}{
		"a holder":             {helperRun{out: held, exit: new(0)}, holderReport{[]string{firstLine}, true}, nil, nil},
		"an incomplete report": {helperRun{out: registryReport("unreadable"), exit: new(0)}, holderReport{nil, false}, nil, nil},
		"a cut report":         {helperRun{out: held[:len(held)-4], exit: new(0)}, holderReport{}, claude.ErrRegistry, nil},
		"data after the end":   {helperRun{out: append(slices.Clone(held), "odd\n"...), exit: new(0)}, holderReport{}, claude.ErrRegistry, nil},
		"a failed run":         {helperRun{out: held, exit: new(1)}, holderReport{}, errHelperFailed, nil},
		"over the bound":       {helperRun{out: make([]byte, claude.RegistryBound+1), exit: new(0)}, holderReport{}, errHelperFailed, []int{5}},
		"never ending":         {helperRun{out: held}, holderReport{}, context.DeadlineExceeded, []int{5}},
	} {
		t.Run(name, func(t *testing.T) {
			_, f, b, l, r := claudePeer(t)
			h := always(c.run).serve(t, l, b.Instance)
			if name == "never ending" {
				if helperTimeout != 30*time.Second {
					t.Fatalf("the default deadline is %v", helperTimeout)
				}
				defer func(d time.Duration) { helperTimeout = d }(helperTimeout)
				helperTimeout = 200 * time.Millisecond
			}
			got, err := scanRegistry(t.Context(), r)
			if !slices.Equal(got.Holders, c.want.Holders) || got.Complete != c.want.Complete || !errors.Is(err, c.err) {
				t.Fatalf("got %+v %v, want %+v %v", got, err, c.want, c.err)
			}
			h.ran(t, registryCommand(t, b), c.killed...)
			f.helperForgotten(t, b, h)
		})
	}
}

// Through startClaude: a holder refuses, an incomplete report needs the
// user's acceptance, and a failed run refuses even with it. A scan that
// refuses issues no start but its own.
func TestScanRegistryStarts(t *testing.T) {
	for name, c := range map[string]struct {
		run    helperRun
		accept bool
		want   error
	}{
		"held, though accepted":   {helperRun{out: heldBy(firstLine), exit: new(0)}, true, errSessionHeld},
		"incomplete":              {helperRun{out: registryReport("unreadable"), exit: new(0)}, false, errScanIncomplete},
		"failed, though accepted": {helperRun{out: registryReport("missing"), exit: new(1)}, true, errHelperFailed},
	} {
		t.Run(name, func(t *testing.T) {
			_, f, b, l, r := claudePeer(t)
			h := always(c.run).serve(t, l, b.Instance)
			i := f.resumeClaude(t, b)
			i.AcceptIncompleteScan = c.accept
			if _, err := r.startClaude(t.Context(), i, scanRegistry, messaging{}); !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
			h.ran(t, registryCommand(t, b))
			f.helperForgotten(t, b, h)
		})
	}
}
