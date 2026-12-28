package boxes

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/wire"
)

const (
	firstLine  = "d2ae018c-2008-5e33-846d-34e9d6734ae1"
	secondLine = "6ecd3fae-aa63-562b-8125-2e95cd4f28f3"
)

func (f *fixture) claude(t *testing.T, b box, agent string, id uint64) child {
	t.Helper()
	i := agentIntent(agent, agent, "")
	i.Harness, i.Operation = "claude", "create"
	s := f.plan(t, b, i, id)
	// Repeat the same job and line IDs in different boxes.
	s.Job = "job-" + agent
	s.Session, s.Starter, s.StockVersion, s.SnapshotPolicy = agent, "owner", 1, "default"
	s.Resolved = startChoices{Folder: "/work", Mode: ClaudeModes[0], Model: "default"}
	check(t, f.saveStart(t.Context(), s, s.Pending))
	check(t, f.settleStart(t.Context(), s.startKey, "started", int(id)))
	return child{s.startKey, int(id)}
}

func blocks() []promptBlock {
	return []promptBlock{{"text", "", []byte("hi")}, {"image", "image/png", []byte{0, 255}}}
}

func encoded(id string) (inputLine, error) {
	return inputLine{LineID: id, LineVersion: "noclip-claude-line/1", Body: []byte("{\"text\":\"字\"}\n")}, nil
}

func (f *fixture) hold(t *testing.T, k child, key, line string) input {
	t.Helper()
	w, send, err := f.saveLine(t.Context(), k, message(key), blocks(), func() (inputLine, error) { return encoded(line) })
	check(t, err)
	if send || w.State != "held" || w.InputID != 0 || w.LineID != line || w.LineBytes != len(w.Body) {
		t.Fatalf("hold %+v send=%v", w, send)
	}
	return w
}

func TestHubRequestOrder(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b, z := f.live(t, "i"), f.live(t, "i")
	k, j := f.claude(t, b, "one", 1), f.claude(t, b, "two", 2)
	other := f.claude(t, z, "one", 1)
	// The lifecycle owner read the box before the prompt arrived.
	before, err := f.load(ctx, b.ID)
	check(t, err)
	a := f.hold(t, k, "z", firstLine)
	check(t, f.rename(ctx, before, "renamed"))
	after, err := f.load(ctx, b.ID)
	check(t, err)
	if after.Label != "renamed" {
		t.Fatal("lifecycle write lost")
	}
	f.reopen(t)
	x := f.hold(t, other, "z", firstLine)
	y := f.hold(t, j, "b", firstLine)
	h := f.hold(t, k, "a", secondLine)
	if a.HubID != 1 || x.HubID != 1 || y.HubID != 2 || h.HubID != 3 {
		t.Fatalf("hub IDs %d %d %d %d", a.HubID, x.HubID, y.HubID, h.HubID)
	}
	got, err := f.openInputs(ctx, after)
	check(t, err)
	if !reflect.DeepEqual(got, []input{a, y, h}) {
		t.Fatalf("order %+v", got)
	}
	f.exec(t, "UPDATE boxes SET last_request_id=? WHERE id=?", math.MaxInt64-1, b.ID)
	last := f.hold(t, j, "last", secondLine)
	if last.HubID != math.MaxInt64 {
		t.Fatal("wrong last request ID")
	}
	_, send, err := f.saveLine(ctx, j, request{Source: "device", Key: "close", Kind: "drain"}, nil, nil)
	if err == nil || send {
		t.Fatal("wrapped counter")
	}
	f.reopen(t)
	if got := f.hold(t, j, "last", secondLine); !reflect.DeepEqual(got, last) {
		t.Fatal("lost retry at limit")
	}
}

func TestPromptRetry(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.claude(t, b, "one", 1)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	held := f.hold(t, k, "z", firstLine)
	if hex.EncodeToString(held.digest) != "9659ecc426c2d1e89f0dcb07cbbf722452cb21ff38bcecf338f824bf768ae97c" {
		t.Fatalf("payload digest %x", held.digest)
	}
	retry := func(w input) {
		t.Helper()
		f.reopen(t)
		got, send, err := f.saveLine(ctx, k, w.request, blocks(), func() (inputLine, error) {
			t.Error("retry called a new encoder")
			return encoded(secondLine)
		})
		check(t, err)
		if send || !reflect.DeepEqual(got, w) {
			t.Fatalf("retry got %+v send=%v want %+v", got, send, w)
		}
	}
	retry(held)
	duplicate := func() {
		_, _, err := f.saveLine(ctx, k, message("duplicate"), blocks(), func() (inputLine, error) { return encoded(firstLine) })
		refused(t, "duplicate line ID", err)
	}
	duplicate()
	stale := held
	stale.HubID++
	_, _, err := f.dispatchHeld(ctx, stale)
	refused(t, "wrong hub ID", err)
	refused(t, "wrong discard ID", f.discardHeld(ctx, stale, "cancelled"))
	f.exec(t, "CREATE TRIGGER interrupt BEFORE UPDATE ON box_requests BEGIN SELECT RAISE(IGNORE); END")
	_, _, err = f.dispatchHeld(ctx, held)
	refused(t, "partial promotion", err)
	f.exec(t, "DROP TRIGGER interrupt")
	retry(held)
	stale = held
	stale.Body, stale.LineVersion = []byte("new\n"), "new"
	w, send, err := f.dispatchHeld(ctx, stale)
	check(t, err)
	if !send || w.InputID != 1 || w.HubID != held.HubID || !bytes.Equal(w.Body, held.Body) || w.LineVersion != held.LineVersion {
		t.Fatalf("dispatch %+v", w)
	}
	retry(w)
	again, send, err := f.dispatchHeld(ctx, held)
	check(t, err)
	if send || !reflect.DeepEqual(again, w) {
		t.Fatal("dispatched twice")
	}
	bad := w
	bad.HubID++
	refused(t, "wrong settlement ID", f.settleInput(ctx, bad, client.Written))
	check(t, f.settleInput(ctx, w, client.Written))
	w.Outcome, w.Body = client.Written, nil
	retry(w)
	duplicate()
	for _, edit := range []func([]promptBlock){
		func(p []promptBlock) { p[0], p[1] = p[1], p[0] },
		func(p []promptBlock) { p[0].Data = []byte("hello") },
		func(p []promptBlock) { p[1].Data[0]++ },
		func(p []promptBlock) { p[1].MediaType = "image/jpeg" },
		func(p []promptBlock) { p[1].Kind, p[1].MediaType = "imagei", "mage/png" },
	} {
		p := blocks()
		edit(p)
		_, _, err := f.saveLine(ctx, k, held.request, p, func() (inputLine, error) { return encoded(firstLine) })
		refused(t, "different blocks", err)
	}
	h := f.hold(t, k, "discard", secondLine)
	if h.HubID != 2 {
		t.Fatal("retry or failed save spent an ID")
	}
	check(t, f.discardHeld(ctx, h, "cancelled"))
	h.State, h.Body = "discarded", nil
	retry(h)
	f.open(t, b)
}

func TestLineSaveRace(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.claude(t, b, "one", 1)
	// Interleave two callers between lookup and save, including an encoder change.
	for _, changed := range []bool{false, true} {
		key, id := "one", firstLine
		if changed {
			key, id = "two", secondLine
		}
		p := blocks()
		if changed {
			p[0].Data = []byte("different")
		}
		var winner input
		got, send, err := f.saveLine(ctx, k, message(key), p, func() (inputLine, error) {
			winner = f.hold(t, k, key, id)
			return inputLine{LineID: id, LineVersion: "new", Body: []byte("new\n")}, nil
		})
		if send || changed && !errors.Is(err, errStale) || !changed && (err != nil || !reflect.DeepEqual(got, winner)) {
			t.Fatalf("race %+v, %v", got, err)
		}
	}
}

func TestHeldLineLimit(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.claude(t, b, "one", 1)
	// This body fits beside input 1, but a hold has no assigned ID yet.
	frame, err := json.Marshal(wire.Request{Op: "write", Process: k.Process, ID: 1, Data: []byte{0}})
	check(t, err)
	line, _ := encoded(firstLine)
	line.Body = bytes.Repeat([]byte("a"), (wire.MaxRequest-len(frame)+4)/4*3)
	line.Body[len(line.Body)-1] = '\n'
	_, send, err := f.saveLine(ctx, k, message("large"), blocks(), func() (inputLine, error) { return line, nil })
	if send || !errors.Is(err, wire.ErrSize) {
		t.Fatalf("largest envelope: %v", err)
	}
	if w := f.hold(t, k, "large", firstLine); w.HubID != 1 {
		t.Fatal("size refusal consumed an ID")
	}
}

func TestLineChecks(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.claude(t, b, "one", 1)
	f.reject(t, "raw message to CLI", k, message("raw"), []byte("raw"))
	for name, edit := range map[string]func(*inputLine){
		"no UUID":          func(l *inputLine) { l.LineID = "" },
		"malformed UUID":   func(l *inputLine) { l.LineID = "g" + firstLine[1:] },
		"no version":       func(l *inputLine) { l.LineVersion = "" },
		"empty line":       func(l *inputLine) { l.Body = nil },
		"no LF":            func(l *inputLine) { l.Body = []byte("{}") },
		"two lines":        func(l *inputLine) { l.Body = []byte("{}\n{}\n") },
		"invalid text":     func(l *inputLine) { l.Body = []byte{255, 10} },
		"cancel on prompt": func(l *inputLine) { l.CancelQueued = true },
	} {
		line, _ := encoded(firstLine)
		edit(&line)
		_, _, err := f.saveLine(ctx, k, message("prompt"), blocks(), func() (inputLine, error) { return line, nil })
		refused(t, name, err)
	}
	init := request{Source: "hub", Key: "init:" + k.Job, Kind: "initialize"}
	encode := func() (inputLine, error) { return encoded(firstLine) }
	for _, q := range []request{
		{Source: "device", Key: init.Key, Kind: init.Kind},
		{Source: "hub", Key: "init:other", Kind: init.Kind},
		{Source: "device", Key: "plain", Kind: "interrupt"},
		{Source: "device", Key: "drain", Kind: "drain"},
	} {
		_, _, err := f.saveLine(ctx, k, q, nil, encode)
		refused(t, "invalid control", err)
	}
	w, send, err := f.saveLine(ctx, k, init, nil, encode)
	check(t, err)
	if !send || w.InputID != 1 || w.HubID != 1 {
		t.Fatalf("init %+v", w)
	}
	f.reopen(t)
	f.open(t, b, w)
	check(t, f.settleInput(ctx, w, client.Written))
	f.control(t, k, "control_ok", firstLine)
	f.event(t, k, "turn", "t", "")
	q := request{Source: "device", Key: "interrupt", Kind: "interrupt", Turn: "t"}
	w, send, err = f.saveLine(ctx, k, q, nil, func() (inputLine, error) { return encoded(secondLine) })
	check(t, err)
	if !send || w.Turn != "t" || w.InputID != 2 || w.HubID != 2 {
		t.Fatalf("interrupt %+v", w)
	}
	q.Turn = "u"
	_, _, err = f.saveLine(ctx, k, q, nil, encode)
	refused(t, "changed interrupt target", err)
}

func TestLocalClose(t *testing.T) {
	for _, kind := range []string{"stop", "drain"} {
		t.Run(kind, func(t *testing.T) {
			f, ctx := newFixture(t), t.Context()
			b := f.live(t, "i")
			k := f.claude(t, b, "one", 1)
			f.exec(t, "UPDATE box_processes SET startup='ready'")
			h := f.hold(t, k, "z", firstLine)
			w, _, err := f.dispatchHeld(ctx, h)
			check(t, err)
			q := request{Source: "device", Key: "close", Kind: kind}
			// A local close can commit while the pending writer owns the child slot.
			local, send, err := f.saveLine(ctx, k, q, nil, nil)
			check(t, err)
			if send || local.State != "local" || local.HubID != 2 || local.InputID != 0 || local.LineID != "" || local.Body != nil {
				t.Fatalf("local %+v", local)
			}
			f.reopen(t)
			f.open(t, b, w)
			again, send, err := f.saveLine(ctx, k, q, nil, func() (inputLine, error) { t.Fatal("encoded a local retry"); return inputLine{}, nil })
			check(t, err)
			if send || !reflect.DeepEqual(again, local) {
				t.Fatalf("local retry %+v", again)
			}
			check(t, f.settleInput(ctx, w, client.Written))
			_, _, err = f.saveLine(ctx, k, message("later"), blocks(), func() (inputLine, error) { return encoded(secondLine) })
			refused(t, "hold after local close", err)
			// A local request with an input is corrupt, even when that input is settled.
			f.exec(t, "INSERT INTO box_inputs VALUES(?,'i',1,2,'device','close','written')", b.ID)
			_, err = f.openInputs(ctx, b)
			refused(t, "local request with a write", err)
			_, _, err = f.saveLine(ctx, k, q, nil, nil)
			refused(t, "corrupt local retry", err)
		})
	}
}

func TestFinalInterrupt(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		f, ctx := newFixture(t), t.Context()
		b := f.live(t, "i")
		k := f.claude(t, b, "one", 1)
		f.exec(t, "UPDATE box_processes SET startup='ready'")
		h := f.hold(t, k, "held", firstLine)
		f.event(t, k, "turn", "t", "")
		q := request{Source: "device", Key: "close", Kind: "stop"}
		encode := func() (inputLine, error) {
			line, _ := encoded(secondLine)
			line.CancelQueued = cancel
			return line, nil
		}
		f.exec(t, `CREATE TRIGGER check_order BEFORE INSERT ON box_inputs
   WHEN (SELECT input_state FROM box_processes)<>'open' BEGIN SELECT RAISE(ABORT,'already closing'); END`)
		f.exec(t, `CREATE TRIGGER interrupt BEFORE UPDATE OF input_state ON box_processes BEGIN SELECT RAISE(IGNORE); END`)
		_, send, err := f.saveLine(ctx, k, q, nil, encode)
		if err == nil || send {
			t.Fatal("partial Stop committed")
		}
		f.exec(t, "DROP TRIGGER interrupt")
		w, send, err := f.saveLine(ctx, k, q, nil, encode)
		check(t, err)
		if !send || w.InputID != 1 || w.HubID != 2 || w.State != "dispatched" || w.CancelQueued != cancel {
			t.Fatalf("Stop %+v", w)
		}
		f.exec(t, "DROP TRIGGER check_order")
		f.reopen(t)
		f.open(t, b, h, w)
		check(t, f.settleInput(ctx, w, client.Written))
		f.event(t, k, "result", "t", "")
		f.reopen(t)
		// Reconsidering Stop after a crash must preserve the chosen write.
		got, send, err := f.saveLine(ctx, k, q, nil, nil)
		check(t, err)
		w.Body, w.Outcome = nil, client.Written
		if send || !reflect.DeepEqual(got, w) {
			t.Fatalf("changed Stop %+v", got)
		}
		_, _, err = f.dispatchHeld(ctx, h)
		refused(t, "dispatch after Stop", err)
		var closing bool
		check(t, f.db.DB.QueryRow(`SELECT input_state='closing' AND last_input_id=1 FROM box_processes`).Scan(&closing))
		if !closing {
			t.Fatal("forgot close due")
		}
	}
}

func TestRequestConstraints(t *testing.T) {
	f, ctx := newFixture(t), t.Context()
	b := f.live(t, "i")
	k := f.claude(t, b, "one", 1)
	f.exec(t, "UPDATE box_processes SET startup='ready'")
	h := f.hold(t, k, "first", firstLine)
	f.hold(t, k, "second", secondLine)
	fail := func(query, reason string) {
		t.Helper()
		_, err := f.db.DB.Exec(query)
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("%s: want %s, got %v", query, reason, err)
		}
	}
	fail("UPDATE boxes SET last_request_id=-1", "CHECK")
	fail("UPDATE box_requests SET hub_id=1 WHERE hub_id=2", "UNIQUE")
	fail("UPDATE box_requests SET line_id='"+firstLine+"' WHERE hub_id=2", "UNIQUE")
	for _, edit := range []string{"hub_id=0", "body_sha=NULL", "body_sha=x'00'", "line_id=NULL", "line_version=NULL",
		"line_version=''", "line_bytes=NULL", "line_bytes=0", "line_bytes=line_bytes+1", "body=NULL",
		"body=x'4142',line_bytes=2", "state='discarded'", "state='local'", "kind='drain'", "kind='stop'", "cancel_queued=0",
		"line_id='d2ae018c-2008-5e33-846d-34e9d6734aeA'", "line_id='d2ae018c-2008-5e33-846d-34e9d6734ae-'"} {
		fail("UPDATE box_requests SET "+edit+" WHERE hub_id=1", "CHECK")
	}
	w, _, err := f.dispatchHeld(ctx, h)
	check(t, err)
	f.exec(t, "UPDATE box_requests SET body=NULL WHERE hub_id=1")
	_, err = f.openInputs(ctx, b)
	refused(t, "pending write lost its line", err)
	f.exec(t, "UPDATE box_requests SET body=? WHERE hub_id=1", w.Body)
	f.exec(t, "DELETE FROM box_inputs")
	_, err = f.openInputs(ctx, b)
	refused(t, "dispatched without input", err)
	// Exercise the index separately from the input close barrier.
	f.exec(t, "UPDATE box_requests SET kind='stop',cancel_queued=1 WHERE hub_id=1")
	for _, edit := range []string{"cancel_queued=NULL", "cancel_queued=2", "kind='drain'", "line_id=NULL,line_version=NULL,line_bytes=NULL"} {
		fail("UPDATE box_requests SET "+edit+" WHERE hub_id=1", "CHECK")
	}
	fail("UPDATE box_requests SET state='dispatched',kind='stop',cancel_queued=0 WHERE hub_id=2", "UNIQUE")
	f.exec(t, "UPDATE box_requests SET kind='drain',state='local',line_id=NULL,line_bytes=NULL,line_version=NULL,body=NULL,body_sha=NULL WHERE hub_id=2")
	for _, edit := range []string{"cancel_queued=0", "body=x'41'", "body_sha=x'41'", "kind='control'", "state='held'"} {
		fail("UPDATE box_requests SET "+edit+" WHERE hub_id=2", "CHECK")
	}
}
