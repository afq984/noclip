package boxes

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

const fileSecret = "private-file-sentinel"

// transcriptPeer is a box whose helpers run for real on a home here. rows
// are from a session file the pinned CLI wrote.
type transcriptPeer struct {
	*outputPeer
	h      *helperBox
	rows   []string
	file   string
	change func(*helperRun) // what goes wrong with the next helper
}

func newTranscriptPeer(t *testing.T) *transcriptPeer {
	t.Helper()
	p := &transcriptPeer{outputPeer: newOutputPeer(t)}
	p.enableClaude(t)
	recorded, err := os.ReadFile("../../transcript/testdata/recorded/claude/stream-json.jsonl")
	check(t, err)
	p.rows = strings.SplitAfter(strings.ReplaceAll(string(recorded), `{"parentUuid"`, `{"note":"`+fileSecret+`","parentUuid"`), "\n")[5:9]
	home := t.TempDir()
	check(t, os.MkdirAll(home+"/.claude/projects/-w", 0700))
	p.file = home + "/.claude/projects/-w/" + firstLine + ".jsonl"
	agent := &helperRun{agent: true, first: map[string]int64{}}
	p.h = &helperBox{runs: map[int]*helperRun{p.k.Process: agent}, script: func(cmd client.Command) *helperRun {
		if cmd.Args[3] != "noclip-range" || cmd.Args[4] != p.b.Home || cmd.Args[5] != firstLine {
			t.Errorf("helper %q", cmd.Args[3:])
		}
		run := exec.Command(cmd.Args[0], slices.Concat(cmd.Args[1:4], []string{home}, cmd.Args[5:])...)
		run.Env, run.Dir = cmd.Env, cmd.Dir
		out, err := run.Output()
		check(t, err)
		r := &helperRun{out: out, err: []byte(fileSecret), pieces: []int{40, 1}, exit: new(0)}
		if p.change != nil {
			p.change(r)
		}
		return r
	}}
	p.h.serve(t, p.l, p.b.Instance)
	return p
}

func (p *transcriptPeer) write(t *testing.T, data ...string) {
	t.Helper()
	check(t, os.WriteFile(p.file, []byte(strings.Join(data, "")), 0600))
}

const (
	slowRow, slowText  = "@slow:2", "slow start more more more more more more more"
	mergedRow, okMerge = "queued B\n\nqueued C", "ok queued B\n\nqueued C"
)

func windowTexts(w claude.Window) (out []string) {
	for _, row := range w.Rows {
		if e := row.Events[0]; e.User != nil {
			out = append(out, e.User.Text)
		} else if e.Text != nil {
			out = append(out, e.Text.Text)
		}
	}
	return out
}

func (p *transcriptPeer) read(t *testing.T, w claude.Window, unfinished bool, want ...string) claude.Window {
	t.Helper()
	w, err := readWindow(t.Context(), p.r, firstLine, w)
	check(t, err)
	if got := windowTexts(w); !slices.Equal(got, want) || w.Unfinished != unfinished {
		t.Fatalf("%q, unfinished %t; want %q, %t", got, w.Unfinished, want, unfinished)
	}
	return w
}

// The window follows the file as it's written, over a restart of the hub, in
// a file longer than the window, and when it's emptied. It leaves nothing of
// the file in the store.
func TestReadWindow(t *testing.T) {
	p := newTranscriptPeer(t)
	if _, err := readWindow(t.Context(), p.r, firstLine, claude.Window{}); !errors.Is(err, claude.ErrNoFile) {
		t.Fatalf("no file yet: %v", err)
	}
	p.write(t, p.rows[0], p.rows[1][:50])
	w := p.read(t, claude.Window{}, true, slowRow)
	p.write(t, p.rows[0], p.rows[1])
	p.read(t, w, false, slowRow, slowText)

	p.restart(t)
	admit(p.r)
	silent := `{"type":"api-request-blob","pad":"` + strings.Repeat("x", 3<<19) + `"}` + "\n"
	p.write(t, p.rows[0], silent, p.rows[1], p.rows[2])
	w = p.read(t, claude.Window{}, false, slowText, mergedRow)
	p.write(t, p.rows[0], silent, p.rows[1], p.rows[2], p.rows[3])
	w = p.read(t, w, false, slowText, mergedRow, okMerge)
	p.write(t)
	p.read(t, w, false)
	p.helperForgotten(t, p.b, p.h)
	noSecret(t, p.fixture, []byte(fileSecret))
}

// A helper that fails, or reports what can't be used, changes nothing, and
// its error holds nothing of the file. The next read catches up.
func TestReadWindowFailure(t *testing.T) {
	p := newTranscriptPeer(t)
	p.write(t, p.rows[0])
	w := p.read(t, claude.Window{}, false, slowRow)
	p.write(t, p.rows[0], p.rows[1])
	for name, c := range map[string]struct {
		change func(*helperRun)
		want   error
	}{
		"a status":     {func(r *helperRun) { r.exit = new(1) }, errHelperFailed},
		"no output":    {func(r *helperRun) { r.out = nil }, claude.ErrRange},
		"a cut body":   {func(r *helperRun) { r.out = r.out[:200] }, claude.ErrRange},
		"a byte short": {func(r *helperRun) { r.out = slices.Delete(r.out, 100, 101) }, claude.ErrRange},
		"a byte more":  {func(r *helperRun) { r.out = slices.Insert(r.out, 100, 'x') }, claude.ErrRange},
	} {
		p.change = c.change
		got, err := readWindow(t.Context(), p.r, firstLine, w)
		if !errors.Is(err, c.want) || strings.Contains(err.Error(), fileSecret) || !slices.Equal(windowTexts(got), []string{slowRow}) {
			t.Fatalf("%s: %q %v, want %v", name, windowTexts(got), err, c.want)
		}
		p.change = nil
		p.read(t, got, false, slowRow, slowText)
	}
	late := &lateCancel{t.Context(), p.h, len(p.h.runs)}
	if got, err := readWindow(late, p.r, firstLine, w); !errors.Is(err, context.Canceled) || !slices.Equal(windowTexts(got), []string{slowRow}) {
		t.Fatalf("cancelled after the read: %q %v", windowTexts(got), err)
	}
	p.change = func(r *helperRun) { r.out = make([]byte, 1<<20+claude.RangeFrame+1) }
	if _, err := readWindow(t.Context(), p.r, firstLine, claude.Window{}); !errors.Is(err, errHelperFailed) {
		t.Fatalf("more than the range asked for: %v", err)
	}
	starts := len(p.h.runs)
	if _, err := readWindow(t.Context(), p.r, "../"+firstLine, w); !errors.Is(err, claude.ErrStart) || len(p.h.runs) != starts {
		t.Fatalf("a session that isn't a UUID: %v", err)
	}
	noSecret(t, p.fixture, []byte(fileSecret))
}

// lateCancel is a context that ends once a helper after the first n is done.
type lateCancel struct {
	context.Context
	h *helperBox
	n int
}

func (c *lateCancel) Err() error {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	if last := c.h.runs[4+len(c.h.runs)]; len(c.h.runs) > c.n && last != nil && last.forgotten {
		return context.Canceled
	}
	return nil
}
