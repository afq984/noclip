package boxes

import (
	"fmt"
	"testing"
)

func TestReadTurns(t *testing.T) {
	p := newOutputPeer(t)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	var agent string
	check(t, p.db.DB.QueryRow("SELECT agent FROM box_drivers").Scan(&agent))
	// read asks of the latest n turns, and says which of them is the first back
	// that took in a message of the user's: 0 for none.
	read := func(user int64, last string, stopped bool) {
		t.Helper()
		for n := int64(0); n <= 6; n++ {
			got, err := ReadTurns(t.Context(), p.db, p.k.Box, p.k.Job, n)
			check(t, err)
			got.Succeeded, got.OpenUser = false, false // TestReadTurnsOpenAndLate
			if want := (Turns{User: user > 0 && n >= user, Last: last, Stopped: stopped}); got != want {
				t.Fatalf("of %d: got %+v, want %+v", n, got, want)
			}
		}
	}
	read(0, "done", false)
	// event saves what the decoder would have, at the next place on stdout.
	end := 1000000
	event := func(kind, turn, payload string, request any) {
		t.Helper()
		end++
		p.exec(t, `INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,turn,version,payload,decision,matched_hub_id)
			SELECT box,instance,process,'stdout',?,0,?,?,1,CAST(? AS BLOB),'applied',? FROM box_starts WHERE box=? AND job=?`,
			end, kind, turn, payload, request, p.k.Box, p.k.Job)
	}
	request := func(id int, source, kind, turn string) {
		t.Helper()
		p.exec(t, `INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,turn,state,body_sha,line_id,line_version,line_bytes)
			VALUES(?,?,?,?,?,?,nullif(?,''),'dispatched',CASE ? WHEN 'message' THEN zeroblob(32) END,?,'1',1)`,
			p.k.Box, id, source, fmt.Sprint("k", id), p.k.Job, kind, turn, kind, fmt.Sprintf("00000000-0000-0000-0000-%012d", id))
	}
	const good, bad = `{"subtype":"success","error":false}`, `{"subtype":"error_during_execution","error":true}`
	// A turn that an agent's message and a notice of the hub's went into.
	request(101, "agent:a-9", "message", "")
	request(102, "noclip:note", "message", "")
	event("receipt", "t1", `{"state":"started"}`, 101)
	event("listed", "t1", `{"list":"user_message_uuids"}`, 102)
	event("result", "t1", good, nil)
	read(0, "done", false)
	// The user's message, taken in later by one that was an agent's.
	request(103, "device", "message", "")
	event("receipt", "t2", `{"state":"started"}`, 101)
	event("receipt", "t2", `{"state":"queued"}`, 103)
	event("result", "t2", good, nil)
	read(0, "done", false)
	event("receipt", "t3", `{"state":"started"}`, 103)
	event("result", "t3", bad, nil)
	read(1, "failed", false)
	// The turn the user's message opened is named after its line.
	request(104, "device", "message", "")
	event("result", "00000000-0000-0000-0000-000000000104", good, nil)
	read(1, "done", false)
	request(105, "device", "interrupt", "t5")
	read(1, "done", true)
	event("result", "t5", bad, nil)
	read(2, "interrupted", false)
}

// The same, from the harness's own lines for a message the user sent.
func TestReadTurnsOfAUsersMessage(t *testing.T) {
	p := newOutputPeer(t)
	ctx := t.Context()
	p.paired(t, "device")
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	var agent string
	check(t, p.db.DB.QueryRow("SELECT agent FROM box_drivers").Scan(&agent))
	b := p.want(t, p.b.ID, "running", 1, 1, p.b.Instance)
	s := prompt(b, p.k)
	s.Agent = agent
	if got := p.admitted(t, s); got.Reason != "" {
		t.Fatal(got.Reason)
	}
	heads, err := p.holdHeads(ctx, b)
	check(t, err)
	w, sent, err := p.dispatchHeld(ctx, heads[0])
	check(t, err)
	if !sent {
		t.Fatal("not sent")
	}
	p.feed(t, `{"type":"command_lifecycle","state":"started","command_uuid":"`+w.LineID+`"}`+"\n"+resultFrame)
	got, err := ReadTurns(ctx, p.db, p.k.Box, p.k.Job, 1)
	check(t, err)
	if !got.User {
		t.Fatalf("got %+v", got)
	}
}

// An open turn that took in a message of the user's is told apart, and a late
// Interrupt is that of the turn it ended.
func TestReadTurnsOpenAndLate(t *testing.T) {
	p := newOutputPeer(t)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	end := 1000000
	event := func(kind, turn, payload string, request any) {
		t.Helper()
		end++
		p.exec(t, `INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,turn,version,payload,decision,matched_hub_id)
			SELECT box,instance,process,'stdout',?,0,?,?,1,CAST(? AS BLOB),'applied',? FROM box_starts WHERE box=? AND job=?`,
			end, kind, turn, payload, request, p.k.Box, p.k.Job)
	}
	request := func(id int, source, kind, turn string) {
		t.Helper()
		p.exec(t, `INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,turn,state,body_sha,line_id,line_version,line_bytes)
			VALUES(?,?,?,?,?,?,nullif(?,''),'dispatched',CASE ? WHEN 'message' THEN zeroblob(32) END,?,'1',1)`,
			p.k.Box, id, source, fmt.Sprint("k", id), p.k.Job, kind, turn, kind, fmt.Sprintf("00000000-0000-0000-0000-%012d", id))
	}
	read := func() Turns {
		t.Helper()
		got, err := ReadTurns(t.Context(), p.db, p.k.Box, p.k.Job, 1)
		check(t, err)
		return got
	}
	p.exec(t, "UPDATE box_drivers SET turn='t2'")
	event("turn", "t1", `{}`, nil)
	event("result", "t1", `{"subtype":"success","error":false}`, nil)
	event("turn", "t2", `{}`, nil)
	if got := read(); got.OpenUser || !got.Succeeded {
		t.Fatalf("got %+v", got)
	}
	request(201, "device", "message", "")
	event("receipt", "t2", `{"state":"started"}`, 201)
	if got := read(); !got.OpenUser {
		t.Fatalf("got %+v", got)
	}
	// An Interrupt of t1 that the harness took when t2 was open, and ended.
	request(202, "device", "interrupt", "t1")
	event("control_ok", "", `{}`, 202)
	event("result", "t2", `{"subtype":"error_during_execution","error":true}`, nil)
	p.exec(t, "UPDATE box_drivers SET turn=NULL")
	if got := read(); got.Last != "interrupted" || got.Stopped || got.Succeeded || got.OpenUser {
		t.Fatalf("got %+v", got)
	}
}
