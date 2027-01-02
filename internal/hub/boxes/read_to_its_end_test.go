package boxes

import (
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/wire"
)

// What an ended process wrote last may reach the box after the hub has seen it
// gone, and isn't given up.
func TestReadToItsEnd(t *testing.T) {
	grace, limit := stopGrace, readLimit
	stopGrace, readLimit = time.Hour, 10*time.Hour
	t.Cleanup(func() { stopGrace, readLimit = grace, limit })
	const mib = 1 << 20
	type look struct {
		end, read int64
		full, due bool // due: the time is up
		paused    bool // at its own limit
		late      bool // so is the limit
		want      bool
	}
	for name, looks := range map[string][]look{
		"all there at once":            {{end: 100, read: 100}, {end: 100, read: 100}, {end: 100, read: 100, due: true, want: true}},
		"last bytes came later":        {{end: 100, read: 100}, {end: 150, read: 100, due: true}, {end: 150, read: 150, want: true}},
		"came later, the command logs": {{end: 100, read: 100}, {end: 150, read: 100, due: true}, {end: 900, read: 150, want: true}},
		"the box had stopped reading":  {{end: 100, read: 100, full: true}, {end: 100, read: 100, full: true, due: true}, {end: 150, read: 100}, {end: 150, read: 150, want: true}},
		"its stream was paused":        {{end: 100, read: 100, paused: true}, {end: 100, read: 100, paused: true, due: true}, {end: 150, read: 100}, {end: 150, read: 150, want: true}},
		"the command floods":           {{end: 100, read: 100}, {end: 100 + 3*mib, read: 100 + mib - 1, full: true, due: true}, {end: 100 + 9*mib, read: 100 + mib, full: true, want: true}},
		"past the limit, last bytes":   {{end: 100, read: 100}, {end: 9 * mib, read: 100 + mib - 1, late: true}, {end: 9 * mib, read: 100 + mib, want: true}},
		"past the limit, a lot unread": {{end: 9 * mib, read: 100}, {end: 9 * mib, read: 3 * mib, late: true}, {end: 9 * mib, read: 9 * mib, want: true}},
		"past the limit, still full":   {{end: 9 * mib, read: 100, full: true}, {end: 9 * mib, read: 3 * mib, full: true, late: true}, {end: 9 * mib, read: 9 * mib, full: true, want: true}},
	} {
		x := &liveLoop{left: map[string]leftOpen{}}
		a := &liveAgent{AgentRun: AgentRun{Run: "j-1"}}
		for i, l := range looks {
			if l.due {
				was := x.left["j-1"]
				was.since = was.since.Add(-2 * stopGrace)
				x.left["j-1"] = was
			}
			if l.late {
				was := x.left["j-1"]
				was.since = was.since.Add(-2 * readLimit)
				x.left["j-1"] = was
			}
			s := wire.Stream{End: l.end, Full: l.full, Paused: l.paused}
			got := readProgress{Stdout: streamProgress{End: l.read}, Stderr: streamProgress{End: l.read}}
			if done := x.readToItsEnd(a, wire.Process{Stdout: s, Stderr: s}, got); done != l.want {
				t.Errorf("%s: look %d: %v", name, i, done)
			}
		}
	}
}
