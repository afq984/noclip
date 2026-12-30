package agy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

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
var Ops = []ops.Served{LoggedOut, Filed, Recent, ends, copies}

type span struct {
	Session         string
	Running, Others bool
	Lo, Hi          int64
}

func (q span) in(home string) Stored { return Stored{home, q.Session, q.Running, q.Others} }

var fileErrors = []error{ErrInput, ErrNotReady, ErrReplaced, os.ErrNotExist}

// LoggedOut says that Antigravity has no login in this home and needs one. With the empty file of
// its pair it goes by the pair's other file, and without it by the older single one. Its settings
// can name another way, so with settings nothing is said, and Antigravity's own words tell.
var LoggedOut = ops.Func[struct{}, bool]{Name: "agy.loggedOut",
	Do: func(_ context.Context, home string, _ struct{}) (bool, error) {
		gone := func(name string) bool {
			_, err := os.Lstat(filepath.Join(home, ".gemini/antigravity-cli", name))
			return errors.Is(err, os.ErrNotExist)
		}
		login := "antigravity-oauth-token"
		if !gone(login + "-unified-session") {
			login += "-unified"
		}
		return gone(login) && gone("settings.json"), nil
	}}

// LoginRefused says whether an error, by the step that a failed result names, is that Google didn't
// take the login. Its words are for people and differ by the kind of login. Its code is HTTP's or,
// where the login ran out, gRPC's. The step is in the file before the result comes.
func (s Source) LoginRefused(ctx context.Context, result []byte) (bool, error) {
	var at struct{ Step *int64 }
	if json.Unmarshal(result, &at) != nil || at.Step == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, readFor)
	defer cancel()
	b, err := s.copy(ctx, *at.Step, *at.Step+1)
	if err != nil || len(b.Rows) == 0 || b.Rows[0].Kind != 17 {
		return false, err
	}
	code := unpack(unpack(b.Rows[0].Body).at(24, 3))[7].number
	return code == 401 || code == 16, nil
}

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
