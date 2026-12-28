package boxes

import (
	"strings"
	"testing"
)

// The fault, the line and the decision to close must survive or roll back together.
func TestBadOutputAtomic(t *testing.T) {
	p := readyPeer(t)
	ctx := t.Context()
	bad := strings.Repeat("x", 5000)
	in, d := p.decode(t, streamMore+bad+"\n"+resultFrame, "")
	save := func() error { return p.commit(ctx, p.k, in, d) }
	p.exec(t, "CREATE TRIGGER fail BEFORE INSERT ON box_stream_ranges BEGIN SELECT RAISE(ABORT,'interrupted'); END")
	refused(t, "fault not saved", save())
	p.status(t, p.k, "ready/open")
	p.progress(t, p.k, checkpoint{}, 0)
	p.exec(t, "DROP TRIGGER fail")
	check(t, save())
	p.restart(t)
	check(t, save())
	p.status(t, p.k, "ready/closing")
	a, err := readAgent(ctx, p.db, p.b.ID, firstLine)
	check(t, err)
	line := a.Driver.BadLine
	if line == nil || line.Bytes != len(bad) || line.Prefix != bad[:512] || !line.More || a.Driver.CutOff != "protocol" {
		t.Fatal(a.Driver, line)
	}
	p.decisions(t, p.k, "refused0")
}
