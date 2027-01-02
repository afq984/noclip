package ops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

type place struct{ Folder, Text string }

var errKnown, errOther = errors.New("known"), errors.New("other")

// where says which home it was done in.
var where = Func[place, []string]{Name: "where", Errors: []error{errOther, errKnown}, Do: func(_ context.Context, home string, q place) ([]string, error) {
	switch q.Text {
	case "known":
		return nil, fmt.Errorf("about %s: %w", home, errKnown)
	case "new":
		return nil, errors.New("only here")
	}
	return []string{home, q.Folder, q.Text}, nil
}}

// inBox is a box whose noclip-ops runs in this process.
func inBox(t *testing.T, all ...Served) Runner {
	return func(ctx context.Context, asked []byte, _ int32) ([]byte, error) {
		in, w := io.Pipe() // which doesn't end after the request
		t.Cleanup(func() { w.Close() })
		go w.Write(asked)
		var out bytes.Buffer
		err := Serve(ctx, in, &out, all)
		return out.Bytes(), err
	}
}

func TestPlaces(t *testing.T) {
	broken := func(out string, err error) Place {
		return Box("/home/x", func(context.Context, []byte, int32) ([]byte, error) { return []byte(out), err })
	}
	box, q := Box("/home/x", inBox(t, where)), place{"/a \"b\"\n", "t"}
	for _, tc := range []struct {
		name string
		p    Place
		q    place
		want string // of what comes back
		is   error
		says string // of another error
	}{
		{"host", Host("/home/h"), q, `["/home/h" "/a \"b\"\n" "t"]`, nil, ""},
		{"box", box, q, `["/home/x" "/a \"b\"\n" "t"]`, nil, ""},
		{"a known error on host", Host("/home/h"), place{Text: "known"}, "", errKnown, ""},
		{"a known error in a box", box, place{Text: "known"}, "", errKnown, ""},
		{"another in a box", box, place{Text: "new"}, "", nil, `"only here"`},
		{"a program without it", Box("/home/x", inBox(t)), q, "", nil, "not one of this program's"},
		{"nowhere", Place{}, q, "", nil, "no place"},
		{"a box without a way in", Box("/home/x", nil), q, "", nil, "no place"},
		{"it can't run", broken("", os.ErrDeadlineExceeded), q, "", os.ErrDeadlineExceeded, ""},
		{"nothing said", broken("", nil), q, "", ErrAnswer, ""},
		{"no JSON", broken("hello", nil), q, "", ErrAnswer, ""},
		{"cut off", broken(`{"A":["a"`, nil), q, "", ErrAnswer, ""},
		{"no answer in it", broken(`{}`, nil), q, "", ErrAnswer, ""},
		{"of another form", broken(`{"A":["a",{"b":1}]}`, nil), q, "", ErrAnswer, ""},
		{"an error of none", broken(`{"Is":9}`, nil), q, "", nil, "noclip-ops where"},
		{"below none", broken(`{"Is":-1}`, nil), q, "", nil, "noclip-ops where"},
		{"control characters", broken(`{"Failed":"a\u001b[31m\nb"}`, nil), q, "", nil, `"a\x1b[31m\nb"`},
		{"too many values", broken(`{"A":[`+strings.Repeat(`"",`, maxValues)+`""]}`, nil), q, "", ErrAnswer, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := where.At(t.Context(), tc.p, tc.q)
			if tc.want != "" {
				if fmt.Sprintf("%q", got) != tc.want || err != nil {
					t.Fatalf("%q, %v", got, err)
				}
				return
			}
			if got != nil || err == nil || tc.is != nil && !errors.Is(err, tc.is) || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("%.200s, %v", fmt.Sprintf("%q", got), err)
			}
		})
	}
}

func TestNames(t *testing.T) {
	if got := Names([]Served{where}); !slices.Equal(got, []string{"where"}) {
		t.Fatalf("Names = %v, want [where]", got)
	}
}
