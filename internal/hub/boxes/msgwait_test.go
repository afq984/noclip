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
