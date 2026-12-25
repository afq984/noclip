package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/transcript"
)

// fileRow is a row that shows name, size bytes long with its newline.
func fileRow(name string, size int) string {
	head := `{"type":"user","message":{"content":"` + name + `"},"pad":"`
	return head + strings.Repeat("x", max(0, size-len(head)-3)) + "\"}\n"
}

// silent is a row that shows nothing.
func silent(size int) string {
	return strings.Replace(fileRow("silent", size), `"user"`, `"mode"`, 1)
}

// rowFile is a session's file. It counts the reads of it.
type rowFile struct {
	data  string
	reads []string
	bytes int                  // that the reads returned
	hook  func(read int) error // runs before each read, which it can fail
}

func (s *rowFile) read(off, n int64) (Range, error) {
	if !validRange(off, n) {
		return Range{}, fmt.Errorf("a range no command reads: %d at %d", n, off)
	}
	s.reads = append(s.reads, fmt.Sprintf("%d+%d", off, n))
	if s.hook != nil {
		if err := s.hook(len(s.reads)); err != nil {
			return Range{}, err
		}
	}
	size := int64(len(s.data))
	if s.data == "missing" {
		return Range{}, nil
	}
	data := []byte(s.data[min(off, size):min(off+n, size)])
	s.bytes += len(data)
	return Range{"1:2", size, data}, nil
}

// names is what the window shows, each row's offset checked against data.
func names(t *testing.T, w Window, data string) (out []string) {
	t.Helper()
	for _, r := range w.Rows {
		e := r.Events[0]
		switch {
		case e.ID.Off != r.Off:
			t.Fatalf("a row at %d has events at %d", r.Off, e.ID.Off)
		case e.Notice != nil:
			out = append(out, e.Notice.Code)
		case e.User == nil || data != "" && !strings.HasPrefix(data[r.Off:], `{"type":"user","message":{"content":"`+e.User.Text+`"`):
			t.Fatalf("no such row at %d: %+v", r.Off, e)
		default:
			out = append(out, e.User.Text)
		}
	}
	return out
}

// dense is a row that shows name and holds n JSON values and keys.
func dense(name string, n int) string {
	return `{"type":"user","message":{"content":"` + name + `"},"pad":["` + strings.Repeat(`,:[{\"`, 9) + `"` + strings.Repeat(",0", n-10) + "]}\n"
}

// text is a row with n spaces and other characters that count as text.
func text(n int) string {
	row := `{"type":"user","message":{"content":"d"},"pad":" "}` + "\n"
	return strings.Replace(row, " ", strings.Repeat(" ", max(1, n)), 1)
}

// wantCut checks whether the window knows of messages before its first. One that
// shows nothing may take it that there are some.
func wantCut(t *testing.T, w Window, data string) {
	t.Helper()
	at := int64(strings.LastIndexByte(data, '\n') + 1)
	if len(w.Rows) > 0 {
		at = min(at, w.Rows[0].Off)
	}
	more := false
	for _, row := range strings.SplitAfter(data[:at], "\n") {
		v, err := transcript.Decode([]byte(row))
		more = more || err == nil && v.Get("type").String() == "user"
	}
	if more && w.start == 0 || at == 0 && w.start > 0 && len(w.Rows) > 0 {
		t.Fatalf("from %d on, messages before it %t, and the window says %t", at, more, w.start > 0)
	}
}

func (s *rowFile) next(t *testing.T, w Window, unfinished bool, want ...string) Window {
	t.Helper()
	w, err := w.Next(t.Context(), s.read)
	if err != nil {
		t.Fatal(err)
	}
	data := s.data
	if slices.Contains(want, "row-too-large") {
		data = ""
	}
	wantCut(t, w, s.data)
	if got := names(t, w, data); !slices.Equal(got, want) || w.Unfinished != unfinished {
		t.Fatalf("%q, unfinished %t; want %q, %t. Reads: %q", got, w.Unfinished, want, unfinished, s.reads)
	}
	return w
}

// A file cut at any byte, then grown to any longer length: the window shows
// its whole rows, and says whether it ends inside one.
func TestWindowPrefixes(t *testing.T) {
	rows := []string{fileRow("a", 0), silent(0), fileRow("字", 0), "not JSON\n", "\n", fileRow("b", 0)}
	all := strings.Join(rows, "")
	want := func(n int) (out []string, end int) {
		for _, row := range rows {
			if end+len(row) > n {
				break
			}
			if v, err := transcript.Decode([]byte(row)); err == nil && v.Get("type").String() == "user" {
				out = append(out, v.Get("message", "content").String())
			}
			end += len(row)
		}
		return out, end
	}
	for first := range len(all) + 1 {
		s := &rowFile{data: all[:first]}
		shown, end := want(first)
		w := s.next(t, Window{}, end < first, shown...)
		for then := first; then <= len(all); then += 1 + (then-first)/3 {
			s.data = all[:then]
			shown, end := want(then)
			s.next(t, w, end < then, shown...)
		}
	}
}

// What each window holds, and how many reads it takes.
func TestWindowSizes(t *testing.T) {
	a, b, c := fileRow("a", 0), fileRow("b", 0), fileRow("c", 0)
	for name, test := range map[string]struct {
		before, after string // the file at an earlier window, if any, and now
		want          []string
		unfinished    bool
		reads         int
	}{
		"empty":                                 {want: nil, reads: 1},
		"short":                                 {after: a + b, want: []string{"a", "b"}, reads: 1},
		"just one usual window":                 {after: a + fileRow("b", mib-len(a)), want: []string{"a", "b"}, reads: 1},
		"a byte more":                           {after: a + fileRow("b", mib-len(a)+1), want: []string{"b"}, reads: 2},
		"a row at the usual window's start":     {after: a + fileRow("b", mib), want: []string{"b"}, reads: 2},
		"a row one byte before it":              {after: a + fileRow("b", mib+1) + c, want: []string{"c"}, reads: 2},
		"a last row that began before it":       {after: a + fileRow("b", mib+1), want: []string{"a", "b"}, reads: 3},
		"a silent end":                          {after: a + b + silent(2*mib), want: []string{"a", "b"}, reads: 3},
		"nothing at all to show":                {after: silent(2 * mib), reads: 3},
		"a byte shorter than the longest row":   {after: a + fileRow("b", RowBound-1), want: []string{"b"}, reads: 3},
		"the longest row":                       {after: a + fileRow("b", RowBound), want: []string{"b"}, reads: 3},
		"a row a byte too long":                 {after: a + fileRow("b", RowBound+1), want: []string{"row-too-large"}, reads: 3},
		"one too long, unfinished":              {after: a + strings.TrimSuffix(fileRow("b", RowBound+9), "\n"), want: []string{"row-too-large"}, unfinished: true, reads: 3},
		"one too long, then another":            {after: fileRow("b", RowBound+1) + c, want: []string{"c"}, reads: 2},
		"one too long, then one unfinished":     {after: fileRow("b", RowBound+1) + c[:9], unfinished: true, reads: 3},
		"a long row still being written":        {after: a + fileRow("b", 3*mib)[:2*mib], want: []string{"a"}, unfinished: true, reads: 3},
		"a valid row's end inside another":      {after: `{"broken":` + strings.TrimSuffix(fileRow("no", 30), "\n") + fileRow("no", 0) + silent(mib-1) + "\n", reads: 3},
		"nothing new":                           {before: a + b, after: a + b, want: []string{"a", "b"}, reads: 1},
		"new rows":                              {before: a, after: a + b + c, want: []string{"a", "b", "c"}, reads: 1},
		"new rows in a long file":               {before: a + silent(mib) + b, after: a + silent(mib) + b + c, want: []string{"b", "c"}, reads: 1},
		"from the last message":                 {before: a + b + silent(3*mib), after: a + b + silent(3*mib) + c, want: []string{"b", "c"}, reads: 1},
		"a new long row":                        {before: silent(3*mib) + a, after: silent(3*mib) + a + fileRow("b", 9*mib), want: []string{"a", "b"}, reads: 1},
		"a long row finished, then another":     {before: silent(3*mib) + a + fileRow("b", 9*mib)[:4*mib], after: silent(3*mib) + a + fileRow("b", 9*mib) + c, want: []string{"a", "b", "c"}, reads: 1},
		"as much as one read takes":             {before: silent(2 * mib), after: silent(2*mib) + fileRow("b", 30*mib) + fileRow("c", mib), want: []string{"b", "c"}, reads: 1},
		"a byte more than one read takes":       {before: silent(2 * mib), after: silent(2*mib) + fileRow("b", 30*mib) + fileRow("c", mib+1), want: []string{"b", "c"}, reads: 3},
		"more than one read takes":              {before: a + silent(mib), after: a + silent(mib) + fileRow("b", 32*mib) + c, want: []string{"c"}, reads: 2},
		"a long row after an empty file":        {before: "empty", after: fileRow("b", 8*mib) + c, want: []string{"b", "c"}, reads: 1},
		"a long row after no file":              {before: "missing", after: fileRow("b", 8*mib) + c, want: []string{"b", "c"}, reads: 1},
		"a first row begun, then finished":      {before: fileRow("b", 8*mib)[:4*mib], after: fileRow("b", 8*mib) + c, want: []string{"b", "c"}, reads: 1},
		"emptied":                               {before: a + b, after: "", reads: 1},
		"emptied, then a row begun":             {before: a + b, after: c[:9], unfinished: true, reads: 1},
		"emptied after being long":              {before: a + silent(2*mib) + b, after: "", reads: 2},
		"cut short":                             {before: a + b + c, after: a + b, want: []string{"a", "b"}, reads: 1},
		"cut short after being long":            {before: silent(3*mib) + b, after: a + silent(mib-1) + c, want: []string{"c"}, reads: 2},
		"replaced by a shorter one with a tail": {before: silent(5 * mib), after: a + b + silent(2*mib), want: []string{"a", "b"}, reads: 3},
		"rewritten in place":                    {before: a + b, after: c + fileRow("d", len(b)), want: []string{"c", "d"}, reads: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var w Window
			var err error
			if test.before != "" {
				if w, err = w.Next(t.Context(), (&rowFile{data: strings.TrimPrefix(test.before, "empty")}).read); err != nil && test.before != "missing" {
					t.Fatal(err)
				}
			}
			s := &rowFile{data: test.after}
			s.next(t, w, test.unfinished, test.want...)
			if len(s.reads) != test.reads {
				t.Errorf("%d reads, want %d: %q", len(s.reads), test.reads, s.reads)
			}
		})
	}
}

// A window that keeps what it had, as the file's end shows nothing, starts the
// file only if it's sure to: the file may have been cut and grown back.
func TestWindowKept(t *testing.T) {
	for _, test := range []struct {
		first string
		want  []string
		cut   bool
	}{
		{dense("a", valueBound+1), []string{"row-too-large"}, false},
		{silent(0) + dense("a", valueBound+1), []string{"row-too-large"}, true},
		{silent(0), nil, true},
	} {
		s := &rowFile{data: test.first + silent(2*mib)}
		w := s.next(t, Window{}, false, test.want...)
		s.data += silent(0)
		if w = s.next(t, w, false, test.want...); w.start > 0 != test.cut {
			t.Errorf("%q: messages before it %t", test.want, w.start > 0)
		}
	}
}

// A read that fails, finds no file, or finds it shorter than the read before
// it did, at each step: an error, and the window as it was.
func TestWindowFailure(t *testing.T) {
	failed := errors.New("the helper failed")
	a, b := fileRow("a", 0), fileRow("b", 0)
	long := a + b + silent(2*mib)
	for name, test := range map[string]struct {
		change func(s *rowFile) error
		first  int // the first read it can happen in
		want   error
	}{
		"failed":  {func(*rowFile) error { return failed }, 1, failed},
		"missing": {func(s *rowFile) error { s.data = "missing"; return nil }, 1, ErrNoFile},
		"shorter": {func(s *rowFile) error { s.data = s.data[:len(s.data)-1]; return nil }, 2, ErrRange},
		"emptied": {func(s *rowFile) error { s.data = ""; return nil }, 2, ErrRange},
	} {
		for at := test.first; at <= 3; at++ {
			was := (&rowFile{data: a}).next(t, Window{}, false, "a")
			for _, w := range []Window{{}, was} {
				s := &rowFile{data: long + silent(33*mib)}
				if w.end == 0 {
					s.data = long
				}
				s.hook = func(read int) error {
					if read == at {
						return test.change(s)
					}
					return nil
				}
				got, err := w.Next(t.Context(), s.read)
				if !errors.Is(err, test.want) || len(s.reads) != at || got.end != w.end || !slices.Equal(names(t, got, ""), names(t, w, "")) {
					t.Errorf("%s in read %d: %+v %v after %q", name, at, got, err, s.reads)
				}
				s.data, s.hook, s.reads = a+b, nil, nil
				s.next(t, got, false, "a", "b")
			}
		}
	}
	// It grows between two reads: the rest comes with the next window.
	s := &rowFile{data: long}
	s.hook = func(read int) error {
		if read == 3 {
			s.data += fileRow("c", 33*mib) + b
		}
		return nil
	}
	w := s.next(t, Window{}, true, "a", "b")
	s.hook = nil
	s.next(t, w, false, "b")
	// The same, where the read ends exactly between two rows.
	s = &rowFile{data: silent(33*mib) + a + silent(2*mib)}
	s.hook = func(read int) error {
		if read == 3 {
			s.data += b
		}
		return nil
	}
	w = s.next(t, Window{}, true, "a")
	s.hook = nil
	s.next(t, w, false, "a", "b")
}

// How much each refresh of a long file reads, in its one read, and what the
// window then shows.
func TestWindowBytes(t *testing.T) {
	a, photo, reply, big := fileRow("a", 0), fileRow("photo", 8*mib), fileRow("reply", 0), fileRow("big", RowBound+9)
	const large = "row-too-large"
	type step struct {
		more string // written before the refresh
		mib  int    // rounded down
		want []string
	}
	for name, test := range map[string]struct {
		file  string
		steps []step
	}{
		"a photo last": {a + silent(20*mib) + photo, []step{{"", 8, []string{"photo"}}, {reply[:9], 8, []string{"photo"}},
			{reply[9:], 8, []string{"photo", "reply"}}, {"", 1, []string{"reply"}}}},
		"silent": {strings.Repeat(silent(4*mib), 10), []step{{"", 1, nil}, {silent(0), 1, nil}, {a[:9], 1, nil}, {a[9:], 1, []string{"a"}}, {"", 1, []string{"a"}}}},
		"a row too long": {a + big[:RowBound+5], []step{{"", 1, []string{large}}, {big[RowBound+5:], 1, []string{large}},
			{silent(0), 1, []string{large}}, {reply, 1, []string{"reply"}}}},
	} {
		s := &rowFile{data: test.file}
		w, err := Window{}.Next(t.Context(), s.read)
		var place int64 // of the notice
		for i, step := range test.steps {
			if err != nil {
				t.Fatal(err)
			}
			if place == 0 && len(w.Rows) > 0 {
				place = w.Rows[0].Off
			}
			s.data, s.bytes, s.reads = s.data+step.more, 0, nil
			w, err = w.Next(t.Context(), s.read)
			if got := names(t, w, ""); !slices.Equal(got, step.want) || len(s.reads) != 1 || s.bytes/mib != step.mib {
				t.Errorf("%s, refresh %d: %q after %d bytes in %q", name, i, got, s.bytes, s.reads)
			} else if slices.Equal(got, []string{large}) && w.Rows[0].Off != place {
				t.Errorf("%s, refresh %d: the notice moved from %d to %d", name, i, place, w.Rows[0].Off)
			}
		}
	}
}

// A window holds at most valueBound JSON values, counted from its end.
func TestWindowValues(t *testing.T) {
	a, b, c := fileRow("a", 0), fileRow("b", 0), fileRow("c", 0)
	small := values([]byte(c)) // as many in each of them
	const large = "row-too-large"
	for name, test := range map[string]struct {
		data string
		want []string
	}{
		"as many as fit":         {a + dense("d", valueBound), []string{"d"}},
		"just those":             {dense("d", valueBound), []string{"d"}},
		"one too many":           {a + dense("d", valueBound+1), []string{large}},
		"too many, then a small": {a + dense("d", valueBound+1) + c, []string{"c"}},
		"in two rows":            {dense("d", valueBound-small) + c, []string{"d", "c"}},
		"too many in two rows":   {a + b + dense("d", valueBound-small+1) + c, []string{"c"}},
		"too many in small rows": {strings.Repeat(`{"type":"mode"}`+"\n", valueBound/3) + a + b, []string{"a", "b"}},
		"none in empty rows":     {a + strings.Repeat("\n", valueBound) + b, []string{"b"}},
		"silent rows after it":   {a + b + strings.Repeat(`{"type":"mode"}`+"\n", valueBound), []string{"b"}},
		"a long text":            {a + text(16*valueBound), []string{"d"}},
		"too long a text":        {a + text(16*valueBound+16), []string{large}},
		"escapes in it":          {a + strings.Replace(text(0), " ", strings.Repeat(`\n`, 16*valueBound+16), 1), []string{large}},
		"letters are free":       {strings.Replace(text(0), " ", strings.Repeat("aZ09+/=", 4*mib), 1), []string{"d"}},
		"none in a text":         {a + `{"type":"user","message":{"content":"b"},"pad":"` + strings.Repeat(`,:[{\"`, valueBound/2) + "\"}\n", []string{"a", "b"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := &rowFile{data: test.data}
			w := s.next(t, Window{}, false, test.want...)
			s.next(t, w, false, test.want...)
		})
	}
	// What is over the limit isn't parsed first.
	s := &rowFile{data: a + dense("d", 4*mib)}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	s.next(t, Window{read: true}, false, large)
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > uint64(2*len(s.data)) {
		t.Errorf("%d bytes allocated for %d", n, len(s.data))
	}
	// The count is right for valid JSON, and never too low for the rest.
	seed := rand.Uint64()
	rnd := rand.New(rand.NewPCG(seed, 2))
	pieces := []string{"{", "}", "[", "]", ",", ":", `"`, `\`, `"a"`, `"\\"`, `"\","`, "0", " ", `"a":0`, "[0]", `{"b":[]}`, "null", "x"}
	for range 200_000 {
		var row string
		for range rnd.IntN(12) {
			row += pieces[rnd.IntN(len(pieces))]
		}
		tokens, depth, d := 0, 0, json.NewDecoder(strings.NewReader(row))
		for first := true; first || depth > 0; first = false {
			token, err := d.Token()
			if err != nil {
				break
			}
			switch token {
			case json.Delim('}'), json.Delim(']'):
				depth--
				continue
			case json.Delim('{'), json.Delim('['):
				depth++
			}
			tokens++
		}
		if got := values([]byte(row)); got < tokens || json.Valid([]byte(row)) && got > 2*tokens {
			t.Fatalf("seed %d: %d values in %q, want %d", seed, got, row, tokens)
		}
	}
}

// canceled is a context that ends after its Err was asked for n times.
type canceled struct {
	context.Context
	n int
}

func (c *canceled) Err() error {
	if c.n--; c.n < 0 {
		return context.Canceled
	}
	return nil
}

// Parsing stops soon after its context ends, and the old window stands.
func TestWindowCanceled(t *testing.T) {
	a := fileRow("a", 0)
	was := (&rowFile{data: a}).next(t, Window{}, false, "a")
	for n := range 20 {
		ctx := &canceled{t.Context(), n}
		w, err := was.Next(ctx, (&rowFile{data: strings.Repeat(a, 500)}).read)
		if !errors.Is(err, context.Canceled) || len(w.Rows) != 1 || ctx.n < -2 {
			t.Fatalf("after %d rows: %d rows, %v, asked %d times", n, len(w.Rows), err, n-ctx.n)
		}
	}
}

// Random histories of a file: rows of many sizes, partial ones, cuts and
// replacements. The window is what the model says, worked out from the whole
// file, and no new row is skipped unless a read can't hold what was written.
func TestWindowRandom(t *testing.T) {
	seed := rand.Uint64()
	rnd := rand.New(rand.NewPCG(seed, 1))
	sizes := []int{0, 0, 0, 300, mib / 3, mib - 1, mib, mib + 1, 3 * mib}
	for range 8 {
		s, w, m, n := &rowFile{}, Window{}, &windowModel{}, 0
		var rest string // of an unfinished row
		for range 12 {
			before, seen := s.data, m.seen
			grew := true
			switch rnd.IntN(8) {
			case 0:
				s.data, rest, grew = s.data[:rnd.IntN(len(s.data)+1)], "", false
			case 1:
				s.data, rest, grew = "", "", false
			}
			for range rnd.IntN(4) {
				n++
				row := fileRow(fmt.Sprint("r", n), sizes[rnd.IntN(len(sizes))])
				if rnd.IntN(3) == 0 {
					row = silent(sizes[rnd.IntN(len(sizes))])
				}
				cut := len(row)
				if rnd.IntN(3) == 0 {
					cut = rnd.IntN(len(row))
				}
				s.data, rest = s.data+rest+row[:cut], row[cut:]
			}
			// A file replaced by a longer one looks as if it had grown.
			if keep := m.end - 1; !grew && keep >= 0 && len(s.data) > keep {
				s.data, rest = s.data[:keep], s.data[keep:]+rest
			}
			if s.data == "" && rnd.IntN(2) == 0 {
				s.data = "missing"
			}
			s.reads = nil
			next, err := w.Next(t.Context(), s.read)
			if s.data == "missing" {
				if s.data = ""; !errors.Is(err, ErrNoFile) || !slices.Equal(names(t, next, ""), names(t, w, "")) {
					t.Fatalf("seed %d: no file: %v", seed, err)
				}
				w, m.seen = next, true
				continue
			}
			if err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
			had := m.end
			want, unfinished := m.next(s.data)
			if got := names(t, next, s.data); !slices.Equal(got, want) || next.Unfinished != unfinished {
				t.Fatalf("seed %d: %d bytes after %d: %q %t, want %q %t; reads %q", seed, len(s.data), len(before), got, next.Unfinished, want, unfinished, s.reads)
			}
			wantCut(t, next, s.data)
			if grew && seen && len(s.data)-had < 28*mib {
				for _, r := range wholeRows(s.data) {
					if r.off >= had && r.name != "" && !slices.Contains(want, r.name) {
						t.Fatalf("seed %d: %s was skipped", seed, r.name)
					}
				}
			}
			w = next
		}
	}
}

type wholeRow struct {
	off  int
	name string // "" if it shows nothing
}

func wholeRows(data string) (out []wholeRow) {
	for off := 0; ; {
		i := strings.IndexByte(data[off:], '\n')
		if i < 0 {
			return out
		}
		row := wholeRow{off: off}
		line, ok := strings.CutPrefix(data[off:off+i], `{"type":"user","message":{"content":"`)
		pad := strings.TrimLeft(line, "r0123456789")
		if rest, padded := strings.CutPrefix(pad, `"},"pad":"`); ok && padded && strings.TrimLeft(rest, "x") == `"}` {
			row.name = line[:len(line)-len(pad)]
		}
		out = append(out, row)
		off += i + 1
	}
}

// windowModel says what a window shows, from the whole file each time.
type windowModel struct {
	seen  bool // a refresh found a file, or none
	end   int  // of the whole rows then
	shown int  // the last message then, or -1
}

func (m *windowModel) next(data string) (names []string, unfinished bool) {
	size, rows := len(data), wholeRows(data)
	from := func(start int) (out []string) {
		m.shown = -1
		for _, r := range rows {
			if r.off >= start && r.name != "" {
				out, m.shown = append(out, r.name), r.off
			}
		}
		return out
	}
	start := m.end - mib
	if m.shown >= 0 {
		start = min(start, m.shown)
	}
	start = max(0, start)
	fresh := !m.seen && size > mib || size < m.end && start > 0 || size-start > 32*mib
	if fresh {
		start = max(0, size-mib)
	}
	if none := m.shown < 0; true {
		if names = from(start); len(names) == 0 && (fresh || !none) {
			names = from(max(0, size-32*mib))
		}
	}
	m.seen, m.end = true, strings.LastIndexByte(data, '\n')+1
	return names, size > m.end
}

// The real helper: a file that isn't there, grows past the usual window, is
// emptied and goes again.
func TestWindowFile(t *testing.T) {
	home := t.TempDir()
	path := home + "/.claude/projects/-w/" + rangeSession + ".jsonl"
	read := func(off, n int64) (Range, error) { return readRange(t, home, off, n) }
	if _, err := (Window{}).Next(t.Context(), read); !errors.Is(err, ErrNoFile) {
		t.Fatalf("no file: %v", err)
	}
	var w Window
	step := func(data string, unfinished bool, want ...string) {
		t.Helper()
		put(t, path, data)
		var err error
		if w, err = w.Next(t.Context(), read); err != nil || !slices.Equal(names(t, w, data), want) || w.Unfinished != unfinished {
			t.Fatalf("%q unfinished %t, %v; want %q %t", names(t, w, data), w.Unfinished, err, want, unfinished)
		}
	}
	a, b := fileRow("a", 0), fileRow("b", 2*mib)
	step(a+b[:mib], true, "a")
	step(a+b, false, "a", "b")
	step(a+b+a, false, "b", "a")
	step(a+b+a, false, "a") // It starts inside b.
	step("", false)
	step(a, false, "a")
	put(t, path, strings.Repeat("y", RowBound+5))
	if w, err := w.Next(t.Context(), read); err != nil || !slices.Equal(names(t, w, ""), []string{"row-too-large"}) || !w.Unfinished {
		t.Fatalf("one endless row: %+v %v", w, err)
	}
}
