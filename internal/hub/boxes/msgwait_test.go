package boxes

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/msgwire"
)

func TestTurnReceipts(t *testing.T) {
	f := newPlayers(t)
	f.play(t, "later", opens, subagent, says("working"), "wait more", noneLeft, goesOn, says("done"))
	f.play(t, "aborted", opens, subagent, abortedAt)
	ask := func(q msgwire.Request) msgwire.Answer {
		t.Helper()
		a := f.request(t, launch.HostID, f.boss, q)
		if !a.OK {
			t.Fatal(a)
		}
		return a
	}
	start := msgwire.Request{Op: "start", Key: "first", Text: "@later", Name: "helper"}
	a := ask(start)
	helper := f.up(t, launch.HostID, a.Agent)
	if !IsSendRID(a.Receipt) || a.Run != helper.Run {
		t.Fatal(a, helper)
	}
	f.turns(t, helper, 1)
	wait := msgwire.Request{Op: "wait", Receipts: []string{a.Receipt}}
	checkTurns := func(states ...string) {
		t.Helper()
		got := ask(wait).Turns
		if len(got) != len(states) {
			t.Fatal(got)
		}
		for i, s := range states {
			if got[i].State != s || got[i].Receipt != wait.Receipts[i] || got[i].Settled == (s == "running" || s == "queued") || got[i].Run != helper.Run || got[i].Since == 0 {
				t.Fatalf("%+v want %v", got, states)
			}
		}
	}
	checkTurns("running")
	other := f.owner(t, f.made, "other")
	for box, who := range map[string]StartedAgent{launch.HostID: helper, f.made: other} {
		if got := f.request(t, box, who, wait); got.Error != "not_found" || len(got.Turns) != 0 {
			t.Fatal(got)
		}
	}
	for code, ids := range map[string][]string{"not_found": {a.Receipt, "b" + strings.Repeat("0", 64)}, "bad_request": {a.Receipt, a.Receipt}} {
		if got := f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "wait", Receipts: ids}); got.Error != code || len(got.Turns) != 0 {
			t.Fatal(got)
		}
	}
	f.hub(t)
	checkTurns("running")
	f.goOn(t, "more")
	f.turns(t, helper, 2)
	checkTurns("completed")
	send := msgwire.Request{Op: "send", Key: "second", Text: "@aborted", To: a.Agent}
	b := ask(send)
	if b.Receipt == a.Receipt || b.Run != a.Run {
		t.Fatal(b)
	}
	wait.Receipts = append(wait.Receipts, b.Receipt)
	f.turns(t, helper, 3)
	checkTurns("completed", "interrupted")
	f.stop(t, helper)
	f.resume(t, helper)
	for _, q := range []msgwire.Request{start, send} {
		want := a
		if q.Op == "send" {
			want = b
		}
		if got := ask(q); got.Run != want.Run || got.Receipt != want.Receipt {
			t.Fatal(got, want)
		}
	}
	checkTurns("completed", "interrupted")
}

func TestTurnOutcomes(t *testing.T) {
	for _, tc := range []struct {
		p    turnResult
		want string
	}{
		{turnResult{Question: "q"}, "question"},
		{turnResult{Status: "failed"}, "error"},
		{turnResult{Error: true}, "error"},
		{turnResult{Agents: 1, Error: true}, "running"},
		{turnResult{Agents: 1, Status: "interrupted"}, "interrupted"},
		{turnResult{Commands: 1}, "completed"},
	} {
		if tc.p.outcome() != tc.want {
			t.Error(tc)
		}
	}
}

func TestReceiptCommand(t *testing.T) {
	f := newTalkers(t)
	boss := f.owner(t, launch.HostID, "boss")
	text := strings.Repeat("\x01", 64<<10)
	call := func(args ...string) msgwire.Answer {
		t.Helper()
		code, out, errs := f.command(t, boss, text, args...)
		var a msgwire.Answer
		if code != 0 || json.Unmarshal([]byte(out), &a) != nil || !a.OK || !IsSendRID(a.Receipt) {
			t.Fatal(code, out, errs)
		}
		return a
	}
	a := call("start", "--name", "helper", "--key", "first", "--json")
	helper := f.up(t, launch.HostID, a.Agent)
	b := call("send", a.Agent, "--json", "--key", "second")
	if b.Run != helper.Run || a.Run != b.Run || a.Receipt == b.Receipt {
		t.Fatal(a, b)
	}
	code, out, errs := f.command(t, boss, "", "wait", "--timeout", "0", a.Receipt, b.Receipt, "--json")
	if code != 124 || strings.Count(out, `"state":"queued"`) != 2 {
		t.Fatal(code, out, errs)
	}
	f.stop(t, helper)
	code, out, errs = f.command(t, boss, "", "wait", "--timeout", "1", "--all", a.Receipt, b.Receipt)
	if code != 0 || !strings.Contains(out, "stopped") {
		t.Fatal(code, out, errs)
	}
}

// Exercise the same indexed read against harness fixtures sent by a device.
func (f *fleet) receiptState(t *testing.T, box, rid, want string) {
	t.Helper()
	x := msgServer{box: box, m: f.m}
	until(t, "receipt "+want, func() bool {
		row, err := x.turnStatus(t.Context(), "device", rid)
		check(t, err)
		return row.State == want
	})
}

func TestWaitSuspended(t *testing.T) {
	f := newPlayers(t)
	f.play(t, "fault", opens, "wait fail", `{"type":"control_response","response":{}}`)
	a := f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "start", Key: "fault", Name: "helper", Text: "@fault"})
	if !a.OK {
		t.Fatal(a)
	}
	kid := f.up(t, launch.HostID, a.Agent)
	f.open(t, kid)
	f.goOn(t, "fail")
	until(t, "a stream fault", func() bool {
		var suspended bool
		check(t, f.db.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM box_stream_ranges f JOIN box_starts s USING(box,instance,process) WHERE s.job=? AND f.kind='fault' AND f.code='unmatched_reply')`, kid.Run).Scan(&suspended))
		return suspended
	})
	got := f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "wait", Receipts: []string{a.Receipt}})
	if !got.OK || len(got.Turns) != 1 || got.Turns[0].State != "error" || got.Turns[0].Detail != "agent_suspended" || !got.Turns[0].Settled {
		t.Fatal(got)
	}
}

func TestWaitIdleAfterSubagents(t *testing.T) {
	f := newPlayers(t)
	f.play(t, "idle", opens, subagent, says("working"), "wait finish", noneLeft)
	a := f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "start", Key: "idle", Name: "helper", Text: "@idle"})
	if !a.OK {
		t.Fatal(a)
	}
	kid := f.up(t, launch.HostID, a.Agent)
	f.turns(t, kid, 1)
	poll := func() msgwire.Turn {
		got := f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "wait", Receipts: []string{a.Receipt}})
		if !got.OK || len(got.Turns) != 1 {
			t.Fatal(got)
		}
		return got.Turns[0]
	}
	if row := poll(); row.Settled {
		t.Fatal(row)
	}
	f.goOn(t, "finish")
	until(t, "no more background agents", func() bool {
		a, err := readAgent(t.Context(), f.db, launch.HostID, kid.Agent)
		check(t, err)
		return a.Background == nil
	})
	if row := poll(); row.Settled {
		t.Fatal(row)
	}
	until(t, "idle settlement", func() bool { return poll().Settled })
	if row := poll(); row.State != "completed" {
		t.Fatal(row)
	}
}

func TestWaitAllAcrossResume(t *testing.T) {
	f := newPlayers(t)
	f.play(t, "old", opens, subagent, says("working"), "exit")
	old := f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "start", Key: "old", Name: "helper", Text: "@old"})
	if !old.OK {
		t.Fatal(old)
	}
	f.ended(t, launch.HostID, old.Agent)
	f.resume(t, StartedAgent{Agent: old.Agent, Run: old.Run})
	f.play(t, "next", opens, subagent, says("working"), noneLeft)
	next := f.request(t, launch.HostID, f.boss, msgwire.Request{Op: "send", To: old.Agent, Key: "next", Text: "@next"})
	if !next.OK || next.Run == old.Run {
		t.Fatal(old, next)
	}
	code, out, errs := f.command(t, f.boss, "", "wait", "--all", "--timeout", "5", old.Receipt, next.Receipt, "--json")
	var got msgwire.Answer
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || len(got.Turns) != 2 || got.Turns[0].State != "stopped" || got.Turns[1].State != "completed" {
		t.Fatal(code, out, errs)
	}
}
