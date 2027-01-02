// Package ops runs the hub's functions where an agent's files are. On Host the hub calls them
// itself. In a box noclip-ops does: a program of the hub's version that runs there once for each
// request, sees only what the box has, and answers.
//
// What a box answers is the box's word, whatever the function. The hub checks it as all that a box
// says, and never uses a path from it on Host.
package ops

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/afq984/noclip/internal/transcript/jsonl"
)

// Place is a home, Host's or a box's. Both can have the same path, so a Place doesn't tell its own:
// only a Func gets it, where the home is. The zero Place is nowhere.
type Place struct {
	home string
	host bool
	run  Runner
}

// Runner runs noclip-ops in a box, with a request on its stdin, which is a line, and returns its
// whole stdout. It fails if that has more bytes than most.
type Runner func(ctx context.Context, request []byte, most int32) ([]byte, error)

func Host(home string) Place { return Place{home: home, host: true} }

func Box(home string, run Runner) Place { return Place{home: home, run: run} }

// Func is one thing to do in a home. Q and A go through JSON on their way to a box and back.
type Func[Q, A any] struct {
	Name string
	Do   func(ctx context.Context, home string, q Q) (A, error)
	// Errors are those that callers tell apart. They come back from a box as themselves.
	Errors []error
	// Most is how many bytes a box's answer can have, if smallAnswer isn't enough.
	Most int32
}

const smallAnswer = 64 << 10

type request struct {
	Name, Home string
	Q          json.RawMessage
}

type answer struct {
	A      json.RawMessage `json:",omitempty"`
	Failed string          `json:",omitempty"`
	Is     int             `json:",omitempty"` // one of Errors, from 1
}

// maxValues bounds what the hub makes of a short answer: a value can take far more than its text.
const maxValues = 1 << 20

// ErrAnswer means that what came back from a box isn't an answer.
var ErrAnswer = errors.New("noclip-ops: no answer")

// Failure is an error of a Func in a box that isn't one of its Errors. Its text has the box's words.
type Failure struct{ name, said string }

func (f *Failure) Error() string { return fmt.Sprintf("noclip-ops %s: %.300q", f.name, f.said) }

// At does f at p.
func (f Func[Q, A]) At(ctx context.Context, p Place, q Q) (a A, err error) {
	if p.host {
		return f.Do(ctx, p.home, q)
	}
	if p.run == nil {
		return a, fmt.Errorf("%s: no place to run it", f.Name)
	}
	asked, err := json.Marshal(q)
	if err == nil {
		asked, err = json.Marshal(request{f.Name, p.home, asked})
	}
	if err != nil {
		return a, err
	}
	out, err := p.run(ctx, append(asked, '\n'), cmp.Or(f.Most, smallAnswer))
	if err != nil {
		return a, fmt.Errorf("noclip-ops %s: %w", f.Name, err)
	}
	var got answer
	if jsonl.Dense(out, maxValues) || json.Unmarshal(out, &got) != nil {
		return a, ErrAnswer // its text can hold anything of the box's
	}
	switch {
	case got.Is > 0 && got.Is <= len(f.Errors):
		return a, f.Errors[got.Is-1]
	case got.Failed != "" || got.Is != 0:
		return a, &Failure{f.Name, got.Failed}
	}
	if json.Unmarshal(got.A, &a) != nil {
		var none A
		return none, ErrAnswer
	}
	return a, nil
}

// Served is a Func of any types.
type Served interface {
	name() string
	serve(ctx context.Context, home string, q json.RawMessage) answer
}

func (f Func[Q, A]) name() string { return f.Name }

func (f Func[Q, A]) serve(ctx context.Context, home string, asked json.RawMessage) answer {
	var q Q
	err := json.Unmarshal(asked, &q)
	if err == nil {
		var a A
		if a, err = f.Do(ctx, home, q); err == nil {
			var out json.RawMessage
			if out, err = json.Marshal(a); err == nil {
				return answer{A: out}
			}
		}
	}
	failed := answer{Failed: err.Error()}
	for i, known := range f.Errors {
		if errors.Is(err, known) {
			failed.Is = i + 1
			break
		}
	}
	return failed
}

// Names returns the registered operation names of all, in order.
func Names(all []Served) []string {
	out := make([]string, len(all))
	for i, f := range all {
		out[i] = f.name()
	}
	return out
}

// Serve answers the one request on in, which doesn't end after it.
func Serve(ctx context.Context, in io.Reader, out io.Writer, all []Served) error {
	var r request
	if err := json.NewDecoder(in).Decode(&r); err != nil {
		return err
	}
	said := answer{Failed: "not one of this program's"}
	for _, f := range all {
		if f.name() == r.Name {
			said = f.serve(ctx, r.Home, r.Q)
			break
		}
	}
	return json.NewEncoder(out).Encode(said)
}
