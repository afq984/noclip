package claude

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/afq984/noclip/internal/transcript"
	rows "github.com/afq984/noclip/internal/transcript/claude"
)

const (
	RowBound    = 32 << 20 // the longest row, its newline included
	usualWindow = 1 << 20
	valueBound  = 1 << 17 // what a window may cost to parse, as values counts it
)

// Row is one row of a session's file that shows something.
type Row struct {
	Off    int64
	Events []transcript.Event
	id     string   // of the message it holds
	block  string   // MESSAGE/INDEX of the agent's block it holds
	merged []string // prompts that it holds before that one
	blocks []digest // a prompt's content
}

func notice(off int64, code string) Row {
	id := transcript.EventID{Off: off}
	return Row{Off: off, Events: []transcript.Event{{ID: id, Kind: "notice", Notice: &transcript.Notice{Code: code}}}}
}

// Window is the end of a session's file, from one read of it. Unfinished
// says that the file went on after the last whole row, so there is more to
// come even if nothing else happens.
type Window struct {
	Rows       []Row
	Unfinished bool
	cut        bool  // the file may go on before Rows
	read       bool  // even if there was no file
	end        int64 // after the last whole row
	last       int64 // its last message, or end
}

// parsing lets one View at a time parse what a box wrote, as that can take much
// memory. It's taken after a View's own locks.
var parsing sync.Mutex

// ErrNoFile reports a session without a file.
var ErrNoFile = errors.New("claude: the session has no file")

// Next returns the window as the file is now. read runs RangeCommand and
// ParseRange. The window starts at w's last message, or usualWindow before the
// end of w's last whole row if that is earlier, so no row is missed between
// the two. If that is more than one read takes, or the file got shorter, it is
// the last usualWindow bytes, and the last RowBound bytes if those show
// nothing. After an error the window returned shows what w did.
func (w Window) Next(ctx context.Context, read func(off, n int64) (Range, error)) (Window, error) {
	start, n, size := max(0, min(w.last, w.end-usualWindow)), int64(RangeBound), int64(0)
	if !w.read {
		n = usualWindow // Look at the file's length before reading it all.
	}
	for try := 0; ; {
		off := max(0, start-1) // The byte before tells whether a row starts there.
		r, err := read(off, n)
		if err == nil && r.ID == "" {
			w.read, err = true, ErrNoFile // Everything in a later file is new.
		} else if err == nil && r.Size < size { // cut short since the last try
			err = ErrRange
		}
		if err != nil {
			return w, err
		}
		n, size = RangeBound, r.Size
		if try == 0 && (off+int64(len(r.Data)) < size || size < w.end && start > 0) {
			try, start = 1, max(0, size-usualWindow)
			continue
		}
		next, err := parseWindow(ctx, r.Data, off, start > 0)
		if err != nil {
			return w, err
		}
		next.Unfinished = off+int64(len(r.Data)) < size || size > 0 && !bytes.HasSuffix(r.Data, []byte("\n"))
		if len(next.Rows) > 0 || start == 0 || try == 2 {
			return next, nil
		}
		if try == 0 && w.last == w.end { // w looked further back, and found no message.
			next.Rows, next.cut = w.Rows, len(w.Rows) == 0 || w.Rows[0].Off > 0
			return next, nil
		}
		try, start = 2, max(0, size-RowBound)
	}
}

// parseWindow reads the whole rows in data, which is at off in the file. With
// inside, the first one starts after a newline. It goes from the last row back.
// At valueBound the window just starts later, as older pages have the rest. If
// nothing shows, a notice stands for a row that is over a bound by itself.
func parseWindow(ctx context.Context, data []byte, off int64, inside bool) (Window, error) {
	parsing.Lock()
	defer parsing.Unlock()
	var out []Row
	from := 0
	if inside {
		if from = bytes.IndexByte(data, '\n') + 1; from == 0 {
			from = len(data)
		}
		if from == RangeBound { // Even the last row is longer than RowBound.
			out = append(out, notice(off+1, "row-too-large"))
		}
	}
	to := max(from, bytes.LastIndexByte(data, '\n')+1)
	w := Window{cut: inside, read: true, end: off + int64(to), last: off + int64(to)}
	for left := valueBound; to > from && ctx.Err() == nil; {
		start := from + bytes.LastIndexByte(data[from:to-1], '\n') + 1
		row, at := data[start:to], off+int64(start)
		n := values(row)
		if left -= n; left < 0 && len(out) > 0 {
			w.cut = true
			break
		}
		if n > valueBound {
			w.cut, out = w.cut || start > from, append(out, notice(at, "row-too-large"))
			break
		}
		if v, err := transcript.Decode(row); err == nil {
			r := Row{Off: at, Events: cut(rows.Parse(v, transcript.Context{Off: at}))}
			if r.link(v); len(r.Events) > 0 {
				if out = append(out, r); w.last == w.end {
					w.last = at
				}
			}
		}
		to = start
	}
	slices.Reverse(out)
	w.Rows = out
	return w, ctx.Err()
}

// values counts row's JSON values and keys, or 1 for each 16 bytes of text if
// that is more, as the parser takes texts apart too. Letters, digits and base64
// are free. The count of values is never too low, and also counts an empty list
// or object as holding one.
func values(row []byte) int {
	n, text, quoted := 1, 0, false
	for i := 0; i < len(row); i++ {
		switch c := row[i]; {
		case c == '\\':
			i++
			text++
		case c == '"':
			quoted = !quoted
		case quoted && !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '+' || c == '/' || c == '='):
			text++
		case !quoted && (c == ',' || c == ':' || c == '[' || c == '{'):
			n++
		}
	}
	return max(n, text/16)
}
