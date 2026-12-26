package boxes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

const (
	startedFrame = `{"type":"command_lifecycle","state":"started","command_uuid":"` + secondLine + `"}` + "\n"
	resultFrame  = `{"type":"result","subtype":"success"}` + "\n"
	resetFrame   = `{"type":"conversation_reset"}` + "\n"
)

func sessionFrame(id string) string {
	return `{"type":"system","subtype":"init","session_id":"` + id + `","user_message_uuids":["` + secondLine + `"]}` + "\n"
}

func (p *outputPeer) decode(t *testing.T, stdout, stderr string) (claude.Input, claude.Output) {
	t.Helper()
	old := p.point(t, p.k)
	in := claude.Input{Checkpoint: claude.Checkpoint{Stdout: old.Stdout, Stderr: old.Stderr, Version: old.Version, State: old.State}, Harness: "claude", Session: firstLine, Stdout: []byte(stdout), Stderr: []byte(stderr), StdoutEOF: true}
	d, err := claude.DecodeRead(in)
	check(t, err)
	return in, d
}

func (p *outputPeer) feed(t *testing.T, stdout string) {
	t.Helper()
	in, d := p.decode(t, stdout, "")
	check(t, p.commit(t.Context(), p.k, in, d))
}

func (p *outputPeer) faultAt(t *testing.T, start, end int64, code string) {
	t.Helper()
	var span streamRange
	check(t, p.db.DB.QueryRow(`SELECT stream,start_offset,end_offset,code FROM box_stream_ranges
 WHERE box=? AND instance=? AND process=? AND stream='stdout' AND kind='fault'`, p.k.Box, p.k.Instance, p.k.Process).Scan(&span.Stream, &span.Start, &span.End, &span.Code))
	if span.Stream != "stdout" || span.Start != start || span.End == nil || *span.End != end || span.Code != code {
		t.Fatalf("wrong fault %+v, want %d..%d %q", span, start, end, code)
	}
}

func (p *outputPeer) driverTurn(t *testing.T, turn string) {
	t.Helper()
	d, err := p.loadDriver(t.Context(), p.b.ID, firstLine)
	check(t, err)
	if d.Session != firstLine || d.Turn != turn {
		t.Fatalf("driver %+v, want original claim and turn %q", d, turn)
	}
}

func TestOutputBoundary(t *testing.T) {
	for _, tc := range []struct{ code, line string }{
		{"session_change", sessionFrame(secondLine)},
		{"reset", resetFrame},
		{"malformed", "broken\n"},
		{"truncated", `{"type":"result"}`},
	} {
		t.Run(tc.code, func(t *testing.T) {
			p := newOutputPeer(t)
			ctx := t.Context()
			p.exec(t, "UPDATE box_processes SET startup='ready'")
			held := p.hold(t, p.k, "early", secondLine)
			w, _, err := p.dispatchHeld(ctx, held)
			check(t, err)
			check(t, p.settleInput(ctx, w, client.Written))
			p.feed(t, startedFrame)
			before := p.point(t, p.k)
			lead := streamMore + streamText
			suffix := resultFrame + streamText
			if tc.code == "truncated" {
				suffix = ""
			}
			in, d := p.decode(t, lead+tc.line+suffix, "diagnostic")
			prefixIn := in
			prefixIn.Stdout = []byte(lead + tc.line)
			want, err := claude.Decode(prefixIn)
			check(t, err)
			end := before.Stdout + want.Stdout
			save := func() error { return p.commit(ctx, p.k, in, d) }
			check(t, save())
			p.restart(t)
			point := checkpoint{end, want.Stderr, decoder{want.Version, want.State}}
			p.progress(t, p.k, point, 2+len(want.Observations))
			p.faultAt(t, before.Stdout+int64(len(lead)), end, tc.code)
			p.driverTurn(t, secondLine)
			p.exec(t, "CREATE TRIGGER immutable BEFORE UPDATE ON box_drivers BEGIN SELECT RAISE(ABORT,'projected twice'); END")
			check(t, save())
			p.progress(t, p.k, point, 2+len(want.Observations))
			p.exec(t, "DROP TRIGGER immutable")
			expected := "applied0,applied1,refused0"
			if tc.code == "session_change" {
				expected += ",refused1"
			}
			p.decisions(t, p.k, expected)
			_, _, err = p.saveLine(ctx, p.k, message("late"), blocks(), func() (inputLine, error) { return encoded(firstLine) })
			refused(t, "write after fault", err)
			p.feed(t, resultFrame)
			p.driverTurn(t, secondLine)
			p.decisions(t, p.k, expected+",refused0")
			p.faultAt(t, before.Stdout+int64(len(lead)), end, tc.code)
			other := p.claude(t, p.b, secondLine, 2)
			p.hold(t, other, "unaffected", firstLine)
		})
	}
}

func TestOutputConflict(t *testing.T) {
	for _, tc := range []struct{ mode, code string }{
		{"stale", "turn_conflict"}, {"ended", "driver_inactive"}, {"helper", "no_driver"}, {"claim", "session_change"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			p := newOutputPeer(t)
			ctx := t.Context()
			original := p.k
			switch tc.mode {
			case "stale":
				p.exec(t, "UPDATE box_drivers SET turn='older'")
			case "ended":
				p.exec(t, "UPDATE box_drivers SET disposition='ended'")
			case "helper":
				p.k = p.worker(t, p.b, "", 2, 2)
			case "claim":
				p.claude(t, p.b, secondLine, 2)
			}
			line := sessionFrame(firstLine)
			if tc.mode == "claim" {
				line = sessionFrame(secondLine)
			}
			// Earlier facts survive. An init's opening turn and listed UUID must
			// be refused together with its session, before any later result.
			const mode = `{"type":"system","subtype":"status","permissionMode":"auto"}` + "\n"
			in, d := p.decode(t, mode+line+resultFrame, "diag")
			save := func() error { return p.commit(ctx, p.k, in, d) }
			check(t, save())
			end := int64(len(mode + line))
			p.faultAt(t, int64(len(mode)), end, tc.code)
			p.decisions(t, p.k, "recorded0,refused0,refused0,refused0")
			if c := p.point(t, p.k); c.Stdout != end || c.Stderr != 4 {
				t.Fatal(c)
			}
			p.restart(t)
			if tc.mode == "stale" {
				p.driverTurn(t, "older")
			} else {
				p.driverTurn(t, "")
			}
			if tc.mode == "claim" {
				holder, err := p.loadDriver(ctx, p.b.ID, secondLine)
				check(t, err)
				if holder.Session != secondLine {
					t.Fatal("lost other claim")
				}
				p.exec(t, "UPDATE box_drivers SET disposition='ended' WHERE agent=?", secondLine)
			}
			// Even with the conflict gone, replay cannot change the decisions.
			p.exec(t, "UPDATE box_drivers SET turn=NULL,disposition='live' WHERE job=?", original.Job)
			check(t, save())
			p.feed(t, resultFrame)
			p.driverTurn(t, "")
			p.decisions(t, p.k, "recorded0,refused0,refused0,refused0,refused0")
			if c := p.point(t, p.k); c.Stdout != end+int64(len(resultFrame)) {
				t.Fatal("stalled after refusal")
			}
		})
	}
}
func controlFrame(id, subtype string) string {
	return `{"type":"control_response","response":{"request_id":"` + id + `","subtype":"` + subtype + `"}}` + "\n"
}

func TestOutputReady(t *testing.T) {
	for _, mode := range []string{"written", "reply", "error"} {
		t.Run(mode, func(t *testing.T) {
			p := newOutputPeer(t)
			ctx, k := t.Context(), p.k
			h := p.hold(t, k, "h", secondLine)
			p.feed(t, controlFrame(firstLine, "success"))
			w := p.initialize(t, k)
			p.feed(t, controlFrame(secondLine, "success")+controlFrame(firstLine, "unknown"))
			if mode != "reply" {
				check(t, p.settleInput(ctx, w, client.Written))
			}
			p.status(t, k, "waiting/open")
			kind := "success"
			if mode == "error" {
				kind = "error"
			}
			in, d := p.decode(t, controlFrame(firstLine, kind), "err")
			save := func() error { return p.commit(ctx, k, in, d) }
			old := p.point(t, k)
			p.exec(t, `CREATE TRIGGER interrupt BEFORE UPDATE OF stdout_consumed ON box_processes BEGIN SELECT RAISE(ABORT,'storage');END`)
			if err := save(); err == nil || !strings.Contains(err.Error(), "storage") {
				t.Fatalf("storage: %v", err)
			}
			p.exec(t, "DROP TRIGGER interrupt")
			p.status(t, k, "waiting/open")
			p.progress(t, k, old, 3)
			check(t, save())
			p.restart(t)
			p.decisions(t, k, "recorded0,recorded0,recorded0,applied2")
			p.progress(t, k, checkpoint{old.Stdout + d.Stdout, 3, decoder{d.Version, d.State}}, 4)
			if mode == "reply" {
				p.status(t, k, "waiting/open")
				check(t, p.settleInput(ctx, w, client.Written))
			}
			check(t, save())
			if mode == "error" {
				p.status(t, k, "failed/closing")
				_, _, err := p.dispatchHeld(ctx, h)
				refused(t, "dispatch after error", err)
				return
			}
			p.status(t, k, "ready/open")
			sent, send, err := p.dispatchHeld(ctx, h)
			check(t, err)
			if !send || sent.InputID != 2 {
				t.Fatal("failed to promote hold")
			}
		})
	}
}

func TestOutputStartupBeforeFault(t *testing.T) {
	p := newOutputPeer(t)
	ctx := t.Context()
	origin, err := scanStart(p.db.DB.QueryRow(selectStart+" WHERE job=?", p.k.Job))
	check(t, err)
	reply := controlFrame(firstLine, "success")
	data := reply + "a hook printed this\n"
	for split := 0; split <= len(data); split++ {
		t.Logf("split at byte %d", split)
		w := p.initialize(t, p.k)
		check(t, p.settleInput(ctx, w, client.Written))
		x := outputReader{k: p.k, commit: p.commit, in: claude.Input{Harness: "claude", Session: firstLine}}
		for _, part := range []string{data[:split], data[split:]} {
			x.in.Stdout = append(x.in.Stdout, part...)
			check(t, x.consume(ctx, p.r.local, nil))
		}
		p.restart(t)
		p.decisions(t, p.k, fmt.Sprintf("applied%d,refused0", w.HubID))
		p.faultAt(t, int64(len(reply)), int64(len(data)), "malformed")
		p.status(t, p.k, "ready/open")

		// Supply the release target only if this job reached readiness.
		// Use the resumed job for the next split.
		p.exit(t, origin, p.k.Process)
		p.exec(t, `UPDATE box_drivers SET resume_job=job WHERE job=? AND EXISTS
			(SELECT 1 FROM box_processes WHERE box=? AND instance=? AND process=? AND startup='ready')`,
			p.k.Job, p.k.Box, p.k.Instance, p.k.Process)
		origin = p.fixture.save(t, p.b, resumeIntent(origin, origin.Job, ""), p.k.ID+1)
		p.k = child{origin.startKey, p.k.Process + 1}
		check(t, p.settleStart(ctx, p.k.startKey, "started", p.k.Process))
		p.wantDriver(t, origin, "live", firstLine, p.k.Process)
	}
}

func TestOutputStartupWithSessionMove(t *testing.T) {
	p := newOutputPeer(t)
	ctx := t.Context()
	check(t, p.settleInput(ctx, p.initialize(t, p.k), client.Written))
	reply := controlFrame(firstLine, "success")
	data := reply + sessionFrame(secondLine)
	p.feed(t, data)
	p.restart(t)
	p.status(t, p.k, "ready/open")
	p.faultAt(t, int64(len(reply)), int64(len(data)), "session_change")
	p.decisions(t, p.k, "applied1,refused0,refused0,refused0")
	p.driverTurn(t, "")
	_, _, err := p.saveLine(ctx, p.k, message("late"), blocks(), func() (inputLine, error) { return encoded(firstLine) })
	refused(t, "write after session move", err)
}

func TestOutputRepeatedInitialize(t *testing.T) {
	p := newOutputPeer(t)
	ctx := t.Context()
	origin, err := scanStart(p.db.DB.QueryRow(selectStart+" WHERE job=?", p.k.Job))
	check(t, err)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	p.exit(t, origin, p.k.Process)
	p.exec(t, "UPDATE box_drivers SET resume_job=job")
	s := p.fixture.save(t, p.b, resumeIntent(origin, "resume", ""), 2)
	check(t, p.settleStart(ctx, s.startKey, "started", 2))
	p.k = child{s.startKey, 2}
	check(t, p.settleInput(ctx, p.initialize(t, p.k), client.Written))
	reply := controlFrame(firstLine, "success")
	p.feed(t, reply)
	p.status(t, p.k, "ready/open")
	// Readiness consumed the Resume target. Another copy of the reply
	// must not require it again or bar the next turn.
	p.restart(t)
	p.feed(t, reply)
	p.feed(t, startedFrame)
	p.decisions(t, p.k, "applied1,applied1,applied0,recorded0")
	p.driverTurn(t, secondLine)
}

func askFrame(q, tool string) string {
	return `{"type":"control_request","request_id":"` + q + `","request":{"subtype":"can_use_tool","tool_use_id":"` + tool + `"}}` + "\n"
}

func TestOutputWithdrawal(t *testing.T) {
	p := newOutputPeer(t)
	ctx, k := t.Context(), p.k
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	cancel := func(q string) string { return `{"type":"control_cancel_request","request_id":"` + q + `"}` + "\n" }
	open := func(q string, want bool) {
		t.Helper()
		check(t, p.db.Tx(ctx, func(c *sql.Conn) error {
			got, err := questionOpen(ctx, c, k, request{Question: q, Turn: secondLine})
			if got != want {
				t.Errorf("question %q open %v, want %v", q, got, want)
			}
			return err
		}))
	}
	p.feed(t, startedFrame+askFrame(firstLine, "one")+askFrame(secondLine, "two"))
	q := request{Source: "device", Key: "int", Kind: "interrupt", Turn: secondLine}
	w, _, err := p.saveLine(ctx, k, q, nil, func() (inputLine, error) { return encoded(requestID(9)) })
	check(t, err)
	check(t, p.settleInput(ctx, w, client.Written))
	p.feed(t, controlFrame(requestID(9), "success"))
	open(firstLine, true)
	open(secondLine, true)
	in, d := p.decode(t, cancel(firstLine), "")
	save := func() error { return p.commit(ctx, k, in, d) }
	check(t, save())
	open(firstLine, false)
	open(secondLine, true)
	p.restart(t)
	check(t, save())
	p.feed(t, cancel(firstLine))
	p.decisions(t, k, "applied0,recorded0,applied0,applied0,applied1,applied0,recorded0")
	open(firstLine, false)
	open(secondLine, true)
	p.driverTurn(t, secondLine)
	p.feed(t, askFrame(firstLine, "new"))
	open(firstLine, true)
	p.feed(t, resultFrame)
	open(firstLine, false)
	open(secondLine, false)
}

func TestOutputRead(t *testing.T) {
	p := newOutputPeer(t)
	p.save = nil // production commit
	admit(p.r)
	data := startedFrame + streamMore + resetFrame + resultFrame + streamText
	n := int64(len(data))
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, data, false)
	p.reply(t, "stderr", 0, 0, "xy", false)
	p.reply(t, "stdout", n, n, "", true)
	p.reply(t, "stderr", 2, 2, "z", false)
	p.reply(t, "stderr", 3, 3, "", true)
	drained(t, ch, n, 3)
	p.driverTurn(t, secondLine)
	p.decisions(t, p.k, "applied0,recorded0,refused0,refused0")
	if !reflect.DeepEqual(p.live, []string{streamMore, resultFrame, streamText}) {
		t.Fatal("lost live frames or published early")
	}
	_, done, err := p.r.begin(t.Context(), true)
	check(t, err)
	done()
	p.restart(t)
	p.driverTurn(t, secondLine)
	p.faultAt(t, int64(len(startedFrame+streamMore)), int64(len(startedFrame+streamMore+resetFrame)), "reset")
}

func TestOutputInvalidDecoder(t *testing.T) {
	p := newOutputPeer(t)
	in, d := p.decode(t, startedFrame, "")
	for _, bad := range []claude.Output{{Version: 1, Stdout: d.Stdout}, {State: d.State, Stdout: d.Stdout}} {
		if err := p.commit(t.Context(), p.k, in, bad); !errors.Is(err, errStale) {
			t.Fatalf("invalid decoder %v", err)
		}
		p.progress(t, p.k, checkpoint{}, 0)
	}
	check(t, p.commit(t.Context(), p.k, in, d))
	p.driverTurn(t, secondLine)
}
func TestOutputReceipts(t *testing.T) {
	p := newOutputPeer(t)
	ctx, k := t.Context(), p.k
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	const queued = `{"type":"command_lifecycle","state":"queued","command_uuid":"` + secondLine + `"}` + "\n"
	first := p.hold(t, k, "first", secondLine)
	in, d := p.decode(t, queued, "")
	save := func() error { return p.commit(ctx, k, in, d) }
	check(t, save())
	w, _, err := p.dispatchHeld(ctx, first)
	check(t, err)
	p.restart(t)
	check(t, save()) // Assignment since the commit cannot manufacture a match.
	p.decisions(t, k, "recorded0")
	p.feed(t, queued)
	check(t, p.settleInput(ctx, w, client.Written))
	p.feed(t, sessionFrame(firstLine))
	q := request{Source: "device", Key: "stop", Kind: "interrupt", Turn: secondLine}
	control, _, err := p.saveLine(ctx, k, q, nil, func() (inputLine, error) { return encoded(firstLine) })
	check(t, err)
	const reply = `{"type":"control_response","response":{"request_id":"` + firstLine + `","subtype":"success","response":{"cancelled":["` + secondLine + `"],"still_queued":["` + secondLine + `"]}}}` + "\n"
	in, d = p.decode(t, reply+resultFrame, "\x00\xfftail")
	check(t, save())
	check(t, p.settleInput(ctx, control, client.Written))
	p.restart(t)
	check(t, save())
	p.driverTurn(t, "")
	p.decisions(t, k, "recorded0,applied1,applied0,applied0,applied1,applied2,applied1,applied1,applied0")
	var n int
	check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_events WHERE version=1").Scan(&n))
	if n != 9 || claude.PayloadVersion != 1 {
		t.Fatalf("payload versions %d", n)
	}
	// Verify the persisted association as the next dispatch sees it.
	next := p.hold(t, k, "next", "d2ae018c-2008-5e33-846d-34e9d6734ae2")
	var rows claude.Queue
	_, send, err := p.promote(ctx, next, &gate{eligible: func(q claude.Queue) (bool, error) { rows = q; return true, nil }})
	check(t, err)
	if !send || len(rows.Written) != 1 || rows.Written[0].LineID != secondLine || rows.Turn != "" || !reflect.DeepEqual(rows.State, d.State) {
		t.Fatalf("bad snapshot %+v", rows)
	}
	want := []claude.PromptEvent{
		{Kind: "receipt", Version: 1, Payload: []byte(`{"state":"queued"}`)},
		{Kind: "listed", Turn: secondLine, Version: 1, Payload: []byte(`{"list":"user_message_uuids"}`), Result: true},
		{Kind: "listed", Version: 1, Payload: []byte(`{"list":"cancelled"}`)},
		{Kind: "listed", Version: 1, Payload: []byte(`{"list":"still_queued"}`)},
	}
	if !reflect.DeepEqual(rows.Written[0].Events, want) {
		t.Fatalf("receipt history %+v", rows.Written)
	}
}

func TestOutputReplay(t *testing.T) {
	p := newOutputPeer(t)
	ctx, k := t.Context(), p.k
	in, d := p.decode(t, startedFrame+resultFrame+sessionFrame(firstLine), "err")
	save := func() error { return p.commit(ctx, k, in, d) }
	check(t, save())
	p.restart(t)
	p.driverTurn(t, secondLine)
	p.exec(t, `CREATE TRIGGER no_driver_change BEFORE UPDATE ON box_drivers BEGIN SELECT RAISE(ABORT,'repeat'); END;
 CREATE TRIGGER no_event_change BEFORE INSERT ON box_events BEGIN SELECT RAISE(ABORT,'repeat'); END;
 CREATE TRIGGER no_checkpoint BEFORE UPDATE ON box_processes BEGIN SELECT RAISE(ABORT,'repeat'); END`)
	check(t, save())
	original := d
	for _, edit := range []func(){
		func() { d.Observations[1].Ordinal = 0 },
		func() { d.Observations[0].Payload = []byte("{}") },
		func() { d.Observations[2].Turn = "other" },
		func() { d.Observations[4].Correlation = secondLine },
		func() { d.Observations = d.Observations[:len(d.Observations)-1] },
		func() { d.State = []byte("{}") },
	} {
		d = original
		d.Observations = append([]claude.Observation(nil), d.Observations...)
		edit()
		refused(t, "changed replay", save())
	}
	d = original
	check(t, save())
	p.exec(t, "DROP TRIGGER no_driver_change;DROP TRIGGER no_event_change;DROP TRIGGER no_checkpoint")
	p.feed(t, resultFrame)
	p.driverTurn(t, "")
	p.decisions(t, k, "applied0,recorded0,applied0,applied0,applied0,recorded0,applied0")
}

func TestOutputBinding(t *testing.T) {
	p := newOutputPeer(t)
	in, d := p.decode(t, startedFrame, "x")
	save := func() error { return p.commit(t.Context(), p.k, in, d) }
	noChange := func() {
		t.Helper()
		refused(t, "stale output", save())
		p.progress(t, p.k, checkpoint{}, 0)
		var clean bool
		check(t, p.db.DB.QueryRow("SELECT turn IS NULL AND NOT EXISTS (SELECT 1 FROM box_stream_ranges) FROM box_drivers").Scan(&clean))
		if !clean {
			t.Fatal("driver or fault survived rollback")
		}
	}
	p.exec(t, "UPDATE boxes SET runtime_dir='/elsewhere'")
	noChange()
	p.exec(t, "UPDATE boxes SET runtime_dir=?", p.m.runtime)
	p.exec(t, "UPDATE boxes SET phase='stopping'")
	noChange()
	p.exec(t, "UPDATE boxes SET phase='running'")
	p.exec(t, "INSERT INTO box_settings SELECT box,2,program,harnesses,picks,state_dir,protect FROM box_settings")
	p.exec(t, "UPDATE boxes SET launch_revision=2")
	noChange()
	p.exec(t, "UPDATE boxes SET launch_revision=1")
	p.exec(t, "UPDATE box_starts SET revision=revision+1")
	noChange()
	p.exec(t, "UPDATE box_starts SET revision=revision-1")
	p.exec(t, "UPDATE box_drivers SET harness='other'")
	noChange()
	p.exec(t, "UPDATE box_drivers SET harness='claude'")
	in.Session = secondLine
	noChange()
	in.Session = firstLine
	p.r.local.id = "other"
	noChange()
	p.r.local.id = p.k.Box
	p.exec(t, "CREATE TRIGGER ignore_update BEFORE UPDATE ON box_drivers BEGIN SELECT RAISE(IGNORE); END")
	noChange()
	p.exec(t, "DROP TRIGGER ignore_update")
	p.exec(t, "CREATE TRIGGER fail_write BEFORE INSERT ON box_events BEGIN SELECT RAISE(ABORT,'disk'); END")
	noChange()
	p.exec(t, "DROP TRIGGER fail_write")
	p.restart(t)
	check(t, save())
	p.driverTurn(t, secondLine)
	p.feed(t, resultFrame)
	p.driverTurn(t, "")
}

func TestOutputCheckpoint(t *testing.T) {
	p := newOutputPeer(t)
	p.feed(t, startedFrame)
	in, d := p.decode(t, resultFrame, "abc")
	before := p.point(t, p.k)
	for _, edit := range []func(*claude.Input){
		func(in *claude.Input) { in.Checkpoint.Stdout-- },
		func(in *claude.Input) { in.Checkpoint.Stderr++ },
		func(in *claude.Input) { in.Version++ },
		func(in *claude.Input) { in.State = []byte("stale") },
	} {
		wrong := in
		edit(&wrong)
		refused(t, "stale position", p.commit(t.Context(), p.k, wrong, d))
		p.progress(t, p.k, before, 2)
		p.driverTurn(t, secondLine)
	}
	check(t, p.commit(t.Context(), p.k, in, d))
	p.driverTurn(t, "")
}
func TestOutputLaterMove(t *testing.T) {
	for _, tc := range []struct{ kind, line string }{
		{"reset", resetFrame}, {"session", sessionFrame(secondLine)}, {"own", sessionFrame(firstLine)}, {"clear", clearFrame + sessionFrame(secondLine)},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			p := newOutputPeer(t)
			ctx := t.Context()
			p.feed(t, "broken\n")
			// An unrelated fault doesn't reserve the entire box.
			attach := startIntent{Kind: "agent", Harness: "claude", Agent: "another", Source: "d", Key: "attach", Operation: "attach", RequestedSession: secondLine}
			proposed := p.plan(t, p.b, attach, 2)
			proposed.Starter, proposed.StockVersion, proposed.SnapshotPolicy = "original", 1, "off"
			proposed.Resolved = startChoices{Folder: "/work", Mode: "auto", Model: "default"}
			save := func() error { return p.saveStart(ctx, proposed, proposed.Pending) }
			p.feed(t, tc.line)
			p.restart(t)
			p.faultAt(t, 0, 7, "malformed")
			p.driverTurn(t, "")
			var moved bool
			check(t, p.db.DB.QueryRow("SELECT bad_move FROM box_processes").Scan(&moved))
			if moved != (tc.kind != "own") {
				t.Error("saved as moved:", moved)
			}
			if tc.kind == "own" {
				// The refused session still matches the original claim.
				p.decisions(t, p.k, "refused0,refused0,refused0,recorded0")
			} else {
				if err := save(); !errors.Is(err, errSessionMove) {
					t.Fatalf("missed move %v", err)
				}
				p.exit(t, start{startKey: p.k.startKey}, p.k.Process)
			}
			check(t, save())
			check(t, p.settleStart(ctx, proposed.startKey, "notStarted", 0))
		})
	}
}

func TestOutputRefusedReady(t *testing.T) {
	for _, tc := range []struct{ edit, code string }{
		{"resume_job=job", "resume_conflict"}, {"session=NULL", "session_change"}, {"disposition='ended'", "driver_inactive"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			p := newOutputPeer(t)
			ctx := t.Context()
			w := p.initialize(t, p.k)
			check(t, p.settleInput(ctx, w, client.Written))
			p.exec(t, "UPDATE box_drivers SET "+tc.edit)
			p.feed(t, controlFrame(secondLine, "success"))
			p.decisions(t, p.k, "recorded0")
			start := p.point(t, p.k).Stdout
			line := controlFrame(firstLine, "success")
			p.feed(t, line+startedFrame)
			p.faultAt(t, start, start+int64(len(line)), tc.code)
			p.status(t, p.k, "waiting/open")
			p.exec(t, "UPDATE box_drivers SET disposition='live',session=?,resume_job=NULL", firstLine)
			p.restart(t)
			p.feed(t, startedFrame)
			p.driverTurn(t, "")
			p.decisions(t, p.k, "recorded0,refused1,refused0,recorded0")
			p.status(t, p.k, "waiting/open")
		})
	}
}

func TestOutputFrameRollback(t *testing.T) {
	p := newOutputPeer(t)
	ctx := t.Context()
	p.feed(t, startedFrame)
	// Refuse the session projection after staging the new frame's turn.
	// Keep the previous frame's result, its checkpoint and all stderr.
	prev := p.point(t, p.k)
	line := sessionFrame(firstLine)
	in, d := p.decode(t, resultFrame+line+resultFrame, "data")
	d.Observations[2].Turn = "wrong"
	check(t, p.commit(ctx, p.k, in, d))
	start := prev.Stdout + int64(len(resultFrame))
	p.faultAt(t, start, start+int64(len(line)), "turn_conflict")
	p.driverTurn(t, "")
	p.decisions(t, p.k, "applied0,recorded0,applied0,refused0,refused0,refused0")
	p.restart(t)
	check(t, p.commit(ctx, p.k, in, d))
	p.feed(t, resultFrame)
	p.decisions(t, p.k, "applied0,recorded0,applied0,refused0,refused0,refused0,refused0")
	p.driverTurn(t, "")
}

func TestOutputStaleQuestion(t *testing.T) {
	p := newOutputPeer(t)
	p.feed(t, startedFrame)
	p.exec(t, "UPDATE box_drivers SET turn='other'")
	start := p.point(t, p.k).Stdout
	line := askFrame(firstLine, "tool")
	p.feed(t, line+resultFrame)
	p.faultAt(t, start, start+int64(len(line)), "turn_conflict")
	p.restart(t)
	p.feed(t, resultFrame)
	p.driverTurn(t, "other")
	p.decisions(t, p.k, "applied0,recorded0,refused0,refused0")
}

func TestOutputStaleResult(t *testing.T) {
	p := newOutputPeer(t)
	p.feed(t, startedFrame)
	p.exec(t, "UPDATE box_drivers SET turn='other'")
	start := p.point(t, p.k).Stdout
	p.feed(t, resultFrame+startedFrame)
	p.faultAt(t, start, start+int64(len(resultFrame)), "turn_conflict")
	p.feed(t, startedFrame)
	p.driverTurn(t, "other")
	p.decisions(t, p.k, "applied0,recorded0,refused0,refused0,recorded0")
}

func TestOutputRace(t *testing.T) {
	p := newOutputPeer(t)
	admit(p.r)
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, startedFrame+streamText, false)
	p.exec(t, "UPDATE boxes SET runtime_dir='/moved'")
	p.reply(t, "stderr", 0, 0, "x", false)
	refused(t, "stale reader", receive(t, ch).err)
	if len(p.live) != 0 {
		t.Fatal("published despite rollback")
	}
	p.progress(t, p.k, checkpoint{}, 0)
	barred(t, p.r)
	p.exec(t, "UPDATE boxes SET runtime_dir=?", p.m.runtime)
	p.restart(t)
	ch = p.run(t)
	p.reply(t, "stdout", 0, 0, startedFrame+streamText, false)
	p.reply(t, "stderr", 0, 0, "x", false)
	n := int64(len(startedFrame + streamText))
	p.reply(t, "stdout", n, n, "", true)
	p.reply(t, "stderr", 1, 1, "", true)
	drained(t, ch, n, 1)
	p.driverTurn(t, secondLine)
	if !reflect.DeepEqual(p.live, []string{streamText}) {
		t.Fatal("did not reload once")
	}
}
func TestOutputInactiveReader(t *testing.T) {
	p := newOutputPeer(t)
	ch := p.run(t)
	p.reply(t, "stdout", 0, 0, startedFrame, false)
	p.exec(t, "UPDATE box_drivers SET disposition='unknown'")
	p.reply(t, "stderr", 0, 0, "1", false)
	n := int64(len(startedFrame))
	p.reply(t, "stdout", n, n, "", false)
	p.reply(t, "stderr", 1, 1, "", false)
	check(t, receive(t, ch).err)
	p.faultAt(t, 0, n, "driver_inactive")
	p.restart(t)
	ch = p.run(t)
	p.reply(t, "stdout", n, n, resultFrame, false)
	p.reply(t, "stderr", 1, 1, "2", false)
	n += int64(len(resultFrame))
	p.reply(t, "stdout", n, n, "", true)
	p.reply(t, "stderr", 2, 2, "", true)
	drained(t, ch, n, 2)
	p.decisions(t, p.k, "refused0,refused0,refused0")
	p.driverTurn(t, "")
}

// The decoder can see an oversized line after a frame the router refuses.
// Stalling there must not strand complete frames between the two.
func TestOutputStallAfterCut(t *testing.T) {
	p := newOutputPeer(t)
	data := resetFrame + startedFrame + streamText
	x := outputReader{k: p.k, commit: p.commit, in: claude.Input{Harness: "claude", Session: firstLine, Stdout: append([]byte(data), make([]byte, claude.MaxLine)...)},
		publish: func(l claude.Live) { p.live = append(p.live, string(l.Frame)) }}
	check(t, x.consume(t.Context(), p.r.local, nil))
	if !x.Stdout.Stalled || !reflect.DeepEqual(p.live, []string{streamText}) || p.point(t, p.k).Stdout != int64(len(data)) {
		t.Fatal("stranded safe suffix")
	}
	p.faultAt(t, 0, int64(len(resetFrame)), "reset")
	p.decisions(t, p.k, "refused0,refused0,recorded0")
	p.feed(t, resultFrame)
	p.driverTurn(t, "")
}
func TestOutputClaimAfterTurn(t *testing.T) {
	p := newOutputPeer(t)
	ctx := t.Context()
	holder := p.claude(t, p.b, secondLine, 2)
	line := sessionFrame(secondLine)
	in, d := p.decode(t, startedFrame+line+resultFrame, "diagnostics")
	save := func() error { return p.commit(ctx, p.k, in, d) }
	// A write failure at the last step rolls back even the safe turn.
	p.exec(t, `CREATE TRIGGER blocked BEFORE UPDATE OF stdout_consumed ON box_processes
 BEGIN SELECT RAISE(IGNORE);END`)
	refused(t, "lost checkpoint", save())
	p.progress(t, p.k, checkpoint{}, 0)
	p.driverTurn(t, "")
	var count int
	check(t, p.db.DB.QueryRow("SELECT count(*) FROM box_stream_ranges").Scan(&count))
	if count != 0 {
		t.Fatal("fault outside checkpoint")
	}
	p.exec(t, "DROP TRIGGER blocked")
	check(t, save())
	p.restart(t)
	p.faultAt(t, int64(len(startedFrame)), int64(len(startedFrame+line)), "session_change")
	p.driverTurn(t, secondLine)
	p.decisions(t, p.k, "applied0,recorded0,refused0,refused0")
	// Releasing the competing claim does not assign the unconsumed
	// result to the earlier turn.
	p.exit(t, start{startKey: holder.startKey}, holder.Process)
	check(t, save())
	p.feed(t, resultFrame)
	p.driverTurn(t, secondLine)
	p.decisions(t, p.k, "applied0,recorded0,refused0,refused0,refused0")
}

func TestOutputSessionEvidence(t *testing.T) {
	p := newOutputPeer(t)
	in, d := p.decode(t, sessionFrame(secondLine), "")
	// A decoder carrying a different session cannot override the job.
	d.Observations[1].Payload = []byte(`{"own":true}`)
	check(t, p.commit(t.Context(), p.k, in, d))
	p.driverTurn(t, "")
	p.faultAt(t, 0, d.Stdout, "session_change")
	p.decisions(t, p.k, "refused0,refused0,refused0")
	p.feed(t, resultFrame)
	p.driverTurn(t, "")
	p.decisions(t, p.k, "refused0,refused0,refused0,refused0")
}

func TestOutputSuspendedBatch(t *testing.T) {
	p := newOutputPeer(t)
	p.feed(t, startedFrame+"broken\n")
	p.restart(t)
	ctx := t.Context()
	in, err := p.r.local.outputStart(ctx, p.k)
	check(t, err)
	original := in.Checkpoint.Stdout
	const count = 1000
	// Group the whole move, including its listed ID. The unrelated
	// receipt stays recorded and the result still has no effect.
	in.Stdout = []byte(strings.Repeat("bad\n", count) + resetFrame + sessionFrame(secondLine) + startedFrame + resultFrame)
	in.Stderr = []byte("xy")
	commits := 0
	x := outputReader{k: p.k, in: in, publish: func(claude.Live) {}}
	x.commit = func(ctx context.Context, k child, in claude.Input, d claude.Output, spans ...streamRange) error {
		commits++
		if commits > 1 {
			t.Fatalf("suspended read required another commit at %d", in.Checkpoint.Stdout)
		}
		return p.commit(ctx, k, in, d, spans...)
	}
	check(t, x.consume(ctx, p.r.local, nil))
	p.restart(t)
	if c := p.point(t, p.k); commits != 1 || c.Stdout != original+int64(len(in.Stdout)) || c.Stderr != 2 {
		t.Fatalf("got %d commits at %d/%d", commits, c.Stdout, c.Stderr)
	}
	p.faultAt(t, int64(len(startedFrame)), original, "malformed")
	p.driverTurn(t, secondLine)
	p.decisions(t, p.k, "applied0,recorded0,refused0,recorded0,refused0")
	p.runAt(t, original, original+int64(len(in.Stdout)-len(startedFrame+resultFrame)), count+2, "malformed", true)
	// A later reset at a checkpoint cannot authorize a shorter replay
	// of another read. Only the first suspension made such a cut.
	extended, more := p.decode(t, resetFrame+startedFrame, "")
	p.feed(t, resetFrame)
	refused(t, "uncommitted suffix", p.commit(ctx, p.k, extended, more))
	p.driverTurn(t, secondLine)
}

func TestOutputBatchReplay(t *testing.T) {
	p := newOutputPeer(t)
	ctx, k := t.Context(), p.k
	p.feed(t, startedFrame)
	old := p.point(t, k)
	check(t, p.observe(ctx, k, old, prefix{}, prefix{}, old.decoder, streamRange{Stream: "stderr", Code: "gap"}))
	// Stderr already suspended this child. The first stdout fault must
	// still get its own range, even in a batch with later faults.
	const bad = "bad\n"
	data := bad + resetFrame + bad + resultFrame + "cut"
	in, d := p.decode(t, data, "")
	save := func() error { return p.commit(ctx, k, in, d) }
	p.exec(t, `CREATE TRIGGER skip_cut BEFORE UPDATE OF bad_count ON box_processes
		WHEN NEW.bad_count=4
		BEGIN SELECT RAISE(IGNORE); END`)
	refused(t, "missing truncated frame", save())
	p.progress(t, k, old, 2)
	p.exec(t, "DROP TRIGGER skip_cut")
	check(t, save())
	p.restart(t)
	p.faultAt(t, old.Stdout, old.Stdout+int64(len(bad)), "malformed")
	p.progress(t, k, checkpoint{old.Stdout + int64(len(data)), 0, decoder{d.Version, d.State}}, 3)
	check(t, save())
	p.runAt(t, old.Stdout, old.Stdout+int64(len(data)), 4, "malformed", true)
	d.Observations[0].Payload = []byte(`{"code":"truncated"}`)
	refused(t, "changed grouped fact", save())
	p.decisions(t, k, "applied0,recorded0,refused0")
	p.driverTurn(t, secondLine)
	_, _, err := p.saveLine(ctx, k, message("late"), blocks(), func() (inputLine, error) { return encoded(firstLine) })
	refused(t, "hold after replay", err)
}
