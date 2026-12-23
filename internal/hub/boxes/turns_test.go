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
	read := func(users int, last string, stopped bool) {
		t.Helper()
		got, err := ReadTurns(t.Context(), p.db, p.k.Box, agent, p.k.Job)
		check(t, err)
		if want := (Turns{UserResults: users, Last: last, Stopped: stopped}); got != want {
			t.Fatalf("got %+v, want %+v", got, want)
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
	read(2, "done", false)
	request(105, "device", "interrupt", "t5")
	read(2, "done", true)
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
	got, err := ReadTurns(ctx, p.db, p.k.Box, agent, p.k.Job)
	check(t, err)
	if got.UserResults != 1 {
		t.Fatalf("got %+v", got)
	}
}
