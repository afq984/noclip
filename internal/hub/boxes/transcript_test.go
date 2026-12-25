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

func viewTexts(v *claude.View) (out []string) {
	for _, row := range v.Items() {
		if e := row.Events[0]; e.User != nil {
			out = append(out, e.User.Text)
		} else if e.Text != nil {
			out = append(out, e.Text.Text)
		}
	}
	return out
}

func refreshView(ctx context.Context, r *router, session string, v *claude.View) (waiting, unfinished bool, err error) {
	return v.Refresh(ctx, func(off, n int64) (claude.Range, error) { return readTranscript(ctx, r, session, off, n) })
}

func (p *transcriptPeer) read(t *testing.T, v *claude.View, unfinished bool, want ...string) {
	t.Helper()
	waiting, more, err := refreshView(t.Context(), p.r, firstLine, v)
	check(t, err)
	if got := viewTexts(v); !slices.Equal(got, want) || more != unfinished || waiting {
		t.Fatalf("%q, unfinished %t, waiting %t; want %q, %t", got, more, waiting, want, unfinished)
	}
}

// A view follows the file as it's written, over a restart of the hub, in
// a file longer than the window, and when it's emptied. It leaves nothing of
// the file in the store.
func TestRefreshView(t *testing.T) {
	p, v := newTranscriptPeer(t), claude.NewView()
	if _, _, err := refreshView(t.Context(), p.r, firstLine, v); !errors.Is(err, claude.ErrNoFile) {
		t.Fatalf("no file yet: %v", err)
	}
	p.write(t, p.rows[0], p.rows[1][:50])
	p.read(t, v, true, slowRow)
	p.write(t, p.rows[0], p.rows[1])
	p.read(t, v, false, slowRow, slowText)

	p.restart(t)
	admit(p.r)
	silent := `{"type":"api-request-blob","pad":"` + strings.Repeat("x", 3<<19) + `"}` + "\n"
	p.write(t, p.rows[0], silent, p.rows[1], p.rows[2])
	v = claude.NewView()
	p.read(t, v, false, slowText, mergedRow)
	p.write(t, p.rows[0], silent, p.rows[1], p.rows[2], p.rows[3])
	p.read(t, v, false, slowText, mergedRow, okMerge)
	p.write(t)
	p.read(t, v, false)
	p.helperForgotten(t, p.b, p.h)
	noSecret(t, p.fixture, []byte(fileSecret))
}

// A helper that fails, or reports what can't be used, changes nothing, and
// its error holds nothing of the file. The next read catches up.
func TestRefreshViewFailure(t *testing.T) {
	p := newTranscriptPeer(t)
	p.write(t, p.rows[0])
	// each failure gets a view of its own, which has read the first row
	view := func() *claude.View {
		p.write(t, p.rows[0])
		v := claude.NewView()
		p.read(t, v, false, slowRow)
		p.write(t, p.rows[0], p.rows[1])
		return v
	}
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
		v := view()
		p.change = c.change
		_, _, err := refreshView(t.Context(), p.r, firstLine, v)
		if !errors.Is(err, c.want) || strings.Contains(err.Error(), fileSecret) || !slices.Equal(viewTexts(v), []string{slowRow}) {
			t.Fatalf("%s: %q %v, want %v", name, viewTexts(v), err, c.want)
		}
		p.change = nil
		p.read(t, v, false, slowRow, slowText)
	}
	v := view()
	late := &lateCancel{t.Context(), p.h, len(p.h.runs)}
	if _, _, err := refreshView(late, p.r, firstLine, v); !errors.Is(err, context.Canceled) || !slices.Equal(viewTexts(v), []string{slowRow}) {
		t.Fatalf("cancelled after the read: %q %v", viewTexts(v), err)
	}
	p.change = func(r *helperRun) { r.out = make([]byte, 1<<20+claude.RangeFrame+1) }
	if _, _, err := refreshView(t.Context(), p.r, firstLine, claude.NewView()); !errors.Is(err, errHelperFailed) {
		t.Fatalf("more than the range asked for: %v", err)
	}
	starts := len(p.h.runs)
	if _, _, err := refreshView(t.Context(), p.r, "../"+firstLine, v); !errors.Is(err, claude.ErrStart) || len(p.h.runs) != starts {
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
