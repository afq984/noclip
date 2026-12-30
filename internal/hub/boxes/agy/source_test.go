package agy

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

// inBox is s as the hub reads it in a box.
func (s Stored) inBox() Source {
	in := s.Source()
	in.Place = ops.Box(s.Home, func(ctx context.Context, asked []byte, most int32) ([]byte, error) {
		var out bytes.Buffer
		err := ops.Serve(ctx, bytes.NewReader(asked), &out, Ops)
		if out.Len() > int(most) {
			return nil, errors.New("too much")
		}
		return out.Bytes(), err
	})
	return in
}

// A conversation reads the same in a box as on the host.
func TestInBox(t *testing.T) {
	s, db := database(t, "schema", "steps")
	appendRows(t, db, 26, 160)
	read := func(from Source) (all []any) {
		add := func(what any, err error) { all = append(all, what, err) }
		add(from.End(t.Context()))
		add(from.Resolve(t.Context(), id(1), "step-1", ""))
		add(from.Prompts(t.Context(), 100))
		add(Filed.At(t.Context(), from.Place, from.Session))
		add(Filed.At(t.Context(), from.Place, id(9)))
		r, _ := reader(s)
		r.source = from
		u := refresh(t, r)
		older, top, err := r.Before(t.Context(), u.Gen, u.Entries[0].ID)
		add(older, err)
		add(r.Entry(t.Context(), u.Gen, older[0].ID))
		u.Gen = ""
		return append(all, u, top)
	}
	want, got := read(s.Source()), read(s.inBox())
	if len(want) != 16 || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %.2000v\nwant %.2000v", got, want)
	}
	// Errors that the readers tell apart.
	for session, want := range map[string]error{id(9): ErrNotReady, "../other": ErrInput} {
		from := s.inBox()
		from.Session = session
		if _, err := from.copy(t.Context(), 0, endStep); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", session, err, want)
		}
		if from.Running = false; want == ErrNotReady {
			want = os.ErrNotExist
		}
		if _, err := from.copy(t.Context(), 0, endStep); !errors.Is(err, want) {
			t.Errorf("%s, ended: %v, want %v", session, err, want)
		}
	}
	execSQL(t, db, "UPDATE trajectory_meta SET cascade_id='wrong'")
	if _, err := s.inBox().copy(t.Context(), 0, endStep); !errors.Is(err, ErrReplaced) {
		t.Error(err)
	}
}

// The largest batch there is fits into an answer.
func TestLargestInBox(t *testing.T) {
	s, db := database(t, "schema")
	execSQL(t, db, "INSERT INTO steps(idx,step_payload) VALUES (0,zeroblob(?)),(1,zeroblob(?))", maxRow, batchBytes-1)
	b, err := s.inBox().copy(t.Context(), 0, endStep)
	if err != nil || len(b.Rows) != 2 || len(b.Rows[1].Body) != maxRow {
		t.Fatal(err, len(b.Rows))
	}
}

// What a box answers may be anything. Nothing goes on by an answer that no conversation gives.
func TestBoxAnswers(t *testing.T) {
	rows := func(all ...int) string {
		var out []string
		for _, i := range all {
			out = append(out, fmt.Sprintf(`{"Idx":%d}`, i))
		}
		return strings.Join(out, ",")
	}
	many := make([]int, maxRows+1)
	for i := range many {
		many[i] = 100 - i
	}
	for name, tc := range map[string]struct {
		trajectory, rows string
		top, good        bool
	}{
		"good":                    {id(1), rows(9, 7, 5), false, true},
		"none at the top":         {id(1), "", true, true},
		"none, and more above":    {id(1), "", false, false},
		"the same row twice":      {id(1), rows(7, 7), true, false},
		"oldest first":            {id(1), rows(5, 7), true, false},
		"before those asked for":  {id(1), rows(5, 4), true, false},
		"after those asked for":   {id(1), rows(101), true, false},
		"too many":                {id(1), rows(many[:]...), true, false},
		"a trajectory that isn't": {"../x", rows(5), true, false},
		"rows without one":        {"", rows(5), true, false},
	} {
		lo, hi := int64(5), int64(101)
		answer, _ := json.Marshal(map[string]any{"A": map[string]any{"Trajectory": tc.trajectory, "Top": tc.top, "Rows": json.RawMessage("[" + tc.rows + "]")}})
		if name == "too many" {
			lo = 0
		}
		from := Source{Session: session, Running: true, Place: ops.Box("/home/x", func(context.Context, []byte, int32) ([]byte, error) { return answer, nil })}
		b, err := from.copy(t.Context(), lo, hi)
		if tc.good != (err == nil) || !tc.good && (!errors.Is(err, ops.ErrAnswer) || len(b.Rows) > 0) {
			t.Errorf("%s: %d rows, %v", name, len(b.Rows), err)
		}
	}
	from := Source{Session: session, Running: true, Place: ops.Box("/home/x", func(context.Context, []byte, int32) ([]byte, error) { return []byte(`{"A":-2}`), nil })}
	if end, err := from.End(t.Context()); !errors.Is(err, ops.ErrAnswer) {
		t.Error("a last step before the first", end, err)
	}
	// Without a place, nothing on the host is read.
	s, _ := database(t, "schema", "steps")
	from = s.Source()
	from.Place = ops.Place{}
	if _, err := from.copy(t.Context(), 0, endStep); err == nil {
		t.Error("read without a place")
	}
}

// Its login is what Antigravity goes by. Its settings may name another way.
func TestLoggedOut(t *testing.T) {
	const older, first, empty = "antigravity-oauth-token", "antigravity-oauth-token-unified", "antigravity-oauth-token-unified-session"
	for _, tc := range []struct {
		files []string
		want  bool
	}{
		{nil, true}, {[]string{older}, false}, {[]string{first, empty}, false}, {[]string{older, first, empty}, false},
		{[]string{first}, true}, {[]string{empty}, true}, {[]string{older, empty}, true}, {[]string{older, first}, false},
		{[]string{"settings.json"}, false},
	} {
		s := Stored{Home: t.TempDir()}
		dir := filepath.Join(s.Home, ".gemini/antigravity-cli")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range tc.files {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := LoggedOut.At(t.Context(), s.inBox().Place, struct{}{}); got != tc.want || err != nil {
			t.Errorf("with %q: %v, %v", tc.files, got, err)
		}
	}
	if got, err := LoggedOut.At(t.Context(), Stored{Home: t.TempDir()}.inBox().Place, struct{}{}); !got || err != nil {
		t.Error("in a new home:", got, err)
	}
}

// Only an error's code says that the login was refused, never its words.
func TestLoginRefused(t *testing.T) {
	s, db := database(t, "schema")
	field := func(n byte, b []byte) []byte { return append([]byte{n<<3 | 2, byte(len(b))}, b...) }
	for i, tc := range []struct {
		kind, code int
		want       bool
	}{{17, 401, true}, {17, 16, true}, {17, 403, false}, {17, 503, false}, {17, 7, false}, {17, 0, false}, {15, 401, false}} {
		body := append(field(2, []byte("Error 401, login")), binary.AppendUvarint([]byte{7 << 3}, uint64(tc.code))...)
		body = field(3, body)
		execSQL(t, db, "INSERT INTO steps(idx,step_type,status,step_payload) VALUES (?,?,3,?)", i, tc.kind, append([]byte{24<<3&0x7f | 2 | 0x80, 24 >> 4, byte(len(body))}, body...))
		if got, err := s.inBox().LoginRefused(t.Context(), fmt.Appendf(nil, `{"status":"failed","step":%d}`, i)); got != tc.want || err != nil {
			t.Errorf("a step of type %d with code %d: %v, %v", tc.kind, tc.code, got, err)
		}
	}
	for _, result := range []string{`{"status":"completed"}`, `{"step":99}`} {
		if got, err := s.inBox().LoginRefused(t.Context(), []byte(result)); got || err != nil {
			t.Error(result, got, err)
		}
	}
	s.Session = id(9)
	if _, err := s.inBox().LoginRefused(t.Context(), []byte(`{"step":0}`)); err == nil {
		t.Error("a file that isn't there says nothing")
	}
}
