package agy

import (
	"context"
	"os"

	"github.com/afq984/noclip/internal/hub/boxes/ops"
)

// Source names a conversation in a box or on the host. Its fields are as Stored's.
type Source struct {
	Place           ops.Place
	Session         string
	Running, Others bool
}

// Source is s, read directly.
func (s Stored) Source() Source {
	return Source{ops.Host(s.Home), s.Session, s.Running, s.Others}
}

// Ops are what noclip-ops does in a box for this package. The files are read there, and what is in
// the rows is worked out by the hub.
var Ops = []ops.Served{Filed, Recent, ends, copies}

type span struct {
	Session         string
	Running, Others bool
	Lo, Hi          int64
}

func (q span) in(home string) Stored { return Stored{home, q.Session, q.Running, q.Others} }

var fileErrors = []error{ErrInput, ErrNotReady, ErrReplaced, os.ErrNotExist}

// Filed says whether a session has a conversation, without opening it.
var Filed = ops.Func[string, bool]{Name: "agy.filed", Errors: fileErrors,
	Do: func(_ context.Context, home, session string) (bool, error) {
		return Stored{Home: home, Session: session}.HasRecord()
	}}

var ends = ops.Func[span, int64]{Name: "agy.end", Errors: fileErrors,
	Do: func(ctx context.Context, home string, q span) (int64, error) { return q.in(home).End(ctx) }}

var copies = ops.Func[span, batch]{Name: "agy.copy", Errors: fileErrors, Most: batchAnswer,
	Do: func(ctx context.Context, home string, q span) (batch, error) { return q.in(home).copy(ctx, q.Lo, q.Hi) }}

// batchAnswer has room for batchBytes and a row of the longest, in base64.
const batchAnswer = 17 << 20

// End is the last step in the file, or -1 if there's none yet.
func (s Source) End(ctx context.Context) (int64, error) {
	end, err := ends.At(ctx, s.Place, span{Session: s.Session, Running: s.Running, Others: s.Others})
	if err == nil && end < -1 {
		return 0, ops.ErrAnswer
	}
	return end, err
}

// copy reads [lo, hi). A box can answer anything, so what the readers go on by is checked: each
// row is older than the last, and there are none only at the top.
func (s Source) copy(ctx context.Context, lo, hi int64) (batch, error) {
	b, err := copies.At(ctx, s.Place, span{s.Session, s.Running, s.Others, lo, hi})
	if err != nil {
		return batch{}, err
	}
	if !uuid.MatchString(b.Trajectory) || len(b.Rows) > maxRows || len(b.Rows) == 0 && !b.Top {
		return batch{}, ops.ErrAnswer
	}
	for _, r := range b.Rows {
		if r.Idx < lo || r.Idx >= hi {
			return batch{}, ops.ErrAnswer
		}
		hi = r.Idx
	}
	return b, nil
}
