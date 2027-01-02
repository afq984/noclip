package boxes

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

const fileSecret = "private-file-sentinel"

// transcripts is an open box with a session's file in its home. rows are from a file the pinned CLI
// wrote.
type transcripts struct {
	*fleet
	r    *router
	rows []string
	file string
}

func newTranscripts(t *testing.T) *transcripts {
	t.Helper()
	p := &transcripts{fleet: newFleet(t, 1)}
	check(t, p.m.SetRunning(t.Context(), p.ids[0], p.s, true))
	p.r = p.opened(t, p.ids[0])
	recorded, err := os.ReadFile("../../transcript/testdata/recorded/claude/stream-json.jsonl")
	check(t, err)
	p.rows = strings.SplitAfter(strings.ReplaceAll(string(recorded), `{"parentUuid"`, `{"note":"`+fileSecret+`","parentUuid"`), "\n")[5:9]
	p.file = filepath.Join(p.s.Home, ".claude/projects/-w", firstLine+".jsonl")
	check(t, os.MkdirAll(filepath.Dir(p.file), 0700))
	return p
}

func (p *transcripts) write(t *testing.T, data ...string) {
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
	return v.Refresh(ctx, func(off, n int64) (claude.Range, error) { return claude.ReadRange(ctx, r.place(), session, off, n) })
}

func (p *transcripts) read(t *testing.T, v *claude.View, unfinished bool, want ...string) {
	t.Helper()
	waiting, more, err := refreshView(t.Context(), p.r, firstLine, v)
	check(t, err)
	if got := viewTexts(v); !slices.Equal(got, want) || more != unfinished || waiting {
		t.Fatalf("%q, unfinished %t, waiting %t; want %q, %t", got, more, waiting, want, unfinished)
	}
}

// A view follows the file as it's written, in a file longer than the window, and when it's emptied.
// It leaves nothing of the file in the store, and no start.
func TestRefreshView(t *testing.T) {
	p, v := newTranscripts(t), claude.NewView()
	if _, _, err := refreshView(t.Context(), p.r, firstLine, v); !errors.Is(err, claude.ErrNoFile) {
		t.Fatalf("no file yet: %v", err)
	}
	p.write(t, p.rows[0], p.rows[1][:50])
	p.read(t, v, true, slowRow)
	p.write(t, p.rows[0], p.rows[1])
	p.read(t, v, false, slowRow, slowText)

	silent := `{"type":"api-request-blob","pad":"` + strings.Repeat("x", 3<<19) + `"}` + "\n"
	p.write(t, p.rows[0], silent, p.rows[1], p.rows[2])
	v = claude.NewView()
	p.read(t, v, false, slowText, mergedRow)
	p.write(t, p.rows[0], silent, p.rows[1], p.rows[2], p.rows[3])
	p.read(t, v, false, slowText, mergedRow, okMerge)
	p.write(t)
	p.read(t, v, false)
	var starts int
	check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_starts").Scan(&starts))
	if starts != 0 {
		t.Errorf("%d starts", starts)
	}
	noSecret(t, p.fixture, []byte(fileSecret))
}

// The longest range comes whole from a box, in the time and the bytes that it has.
func TestLongestRange(t *testing.T) {
	p := newTranscripts(t)
	data := bytes.Repeat([]byte("\x00\"\\\n,[{:"), (claude.RangeBound+100)/8)
	check(t, os.WriteFile(p.file, data, 0600))
	begun := time.Now()
	r, err := claude.ReadRange(t.Context(), p.r.place(), firstLine, 50, claude.RangeBound)
	if err != nil || r.Size != int64(len(data)) || !bytes.Equal(r.Data, data[50:50+claude.RangeBound]) {
		t.Fatalf("%d bytes of %d, %v", len(r.Data), r.Size, err)
	}
	t.Log(time.Since(begun))
}

// A read that fails, or an answer that can't be used, changes nothing, and its error holds nothing of
// the file. The next read catches up.
func TestRefreshViewFailure(t *testing.T) {
	p := newTranscripts(t)
	program := opsProgram
	// each failure gets a view of its own, which has read the first row
	view := func() *claude.View {
		p.write(t, p.rows[0])
		v := claude.NewView()
		p.read(t, v, false, slowRow)
		p.write(t, p.rows[0], p.rows[1])
		return v
	}
	for name, c := range map[string]struct {
		script string
		want   error
	}{
		"a status":      {"exit 1", ops.ErrAnswer},
		"a cut answer":  {program + " | head -c 200", ops.ErrAnswer},
		"a byte more":   {program + "; echo x", ops.ErrAnswer},
		"another range": {"read -r asked; printf '%s\\n' \"$asked\" | sed 's/\"N\":[0-9]*/\"N\":9/' | " + program, claude.ErrRange},
		"too much":      {"head -c 50000000 /dev/zero", client.ErrProtocol},
		"no end":        {"exec sleep 60", context.DeadlineExceeded},
	} {
		v := view()
		script := filepath.Join(t.TempDir(), "ops")
		check(t, os.WriteFile(script, []byte("#!/bin/sh\n"+c.script+"\n"), 0700))
		limit := opsTimeout
		opsProgram = script
		if c.want == context.DeadlineExceeded {
			opsTimeout = 200 * time.Millisecond
		}
		_, _, err := refreshView(t.Context(), p.r, firstLine, v)
		opsProgram, opsTimeout = program, limit
		if !errors.Is(err, c.want) || strings.Contains(err.Error(), fileSecret) || !slices.Equal(viewTexts(v), []string{slowRow}) {
			t.Fatalf("%s: %q %v, want %v", name, viewTexts(v), err, c.want)
		}
		p.read(t, v, false, slowRow, slowText)
	}
	v := view()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := refreshView(ctx, p.r, firstLine, v); !errors.Is(err, context.Canceled) || !slices.Equal(viewTexts(v), []string{slowRow}) {
		t.Fatalf("cancelled: %q %v", viewTexts(v), err)
	}
	if _, _, err := refreshView(t.Context(), p.r, "../"+firstLine, v); !errors.Is(err, claude.ErrStart) {
		t.Fatalf("a session that isn't a UUID: %v", err)
	}
	noSecret(t, p.fixture, []byte(fileSecret))
}
