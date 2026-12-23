package boxes

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// history gives the box n older turns: each a message of the device, its write,
// and what Claude Code says of one. In this run, or in runs of 500 before it.
func (p *outputPeer) history(t *testing.T, from, n int, here bool) {
	t.Helper()
	const c = `WITH RECURSIVE c(i) AS (SELECT ?1+1 UNION ALL SELECT i+1 FROM c WHERE i<?2) `
	// The run a turn is in: this one's job and process, or an ended one's.
	job, process := "'"+p.k.Job+"'", fmt.Sprint(p.k.Process)
	if !here {
		job, process = "'old-'||((i-1)/500)", "(1000+(i-1)/500)"
		for j := from / 500; j < (n+499)/500; j++ {
			p.exec(t, `INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,session,folder,mode,model,starter,stock_version,snapshot_policy,operation,outcome,process,expected_job,origin_job,accept_incomplete_scan,requested_folder,requested_mode,requested_model)
				SELECT box,instance,1000+?1,'old-'||?1,kind,source,'old-'||?1,agent,harness,revision,session,folder,mode,model,starter,stock_version,snapshot_policy,operation,outcome,1000+?1,expected_job,origin_job,accept_incomplete_scan,requested_folder,requested_mode,requested_model
				FROM box_starts WHERE box=?2 AND job=?3`, j, p.k.Box, p.k.Job)
			p.exec(t, `INSERT INTO box_processes(box,instance,process,startup,adapter_version,adapter_state,input_state,exit_code,forget_state)
				SELECT box,instance,1000+?1,'ready',adapter_version,adapter_state,'closed',0,'forgotten' FROM box_processes WHERE box=?2 AND process=?3`, j, p.k.Box, p.k.Process)
		}
	}
	line := "printf('%08x-1111-4111-8111-%012x',i,i)"
	p.exec(t, c+`INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,state,body_sha,line_id,line_version,line_bytes)
		SELECT ?3,100+i,'device','send/old'||i,`+job+`,'message','dispatched',zeroblob(32),`+line+`,'1',100 FROM c`, from, n, p.k.Box)
	p.exec(t, c+`INSERT INTO box_inputs(box,instance,process,input_id,source,request_key,outcome)
		SELECT ?3,?4,`+process+`,100+i,'device','send/old'||i,'written' FROM c`, from, n, p.k.Box, p.k.Instance)
	p.exec(t, c+`INSERT INTO box_sends(device_id,rid,req_sha,box,agent,kind,hub_id,accepted_at,at,version)
		SELECT 'device','b'||printf('%064x',1000000+i),zeroblob(32),?3,(SELECT agent FROM box_starts WHERE job=?4),'message',100+i,1,1,i FROM c`, from, n, p.k.Box, p.k.Job)
	p.exec(t, c+`INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,turn,correlation,version,payload,decision,matched_hub_id)
		SELECT ?3,?4,`+process+`,'stdout',1000+i*10+k.o,k.n,k.kind,`+line+`,CASE k.m WHEN 1 THEN `+line+` WHEN 2 THEN ?5 END,1,CAST(k.pay AS BLOB),'applied',CASE k.m WHEN 1 THEN 100+i END
		FROM c, (SELECT 1 o,0 n,'receipt' kind,1 m,'{"state":"queued"}' pay
			UNION ALL SELECT 2,0,'turn',0,'{"by":"started"}' UNION ALL SELECT 2,1,'receipt',1,'{"state":"started"}'
			UNION ALL SELECT 3,0,'session',2,'{"own":true}' UNION ALL SELECT 3,1,'listed',1,'{"list":"user_message_uuids"}'
			UNION ALL SELECT 4,0,'result',0,'{"error":false,"stop":"end_turn","subtype":"success","terminal":"completed"}') k`,
		from, n, p.k.Box, p.k.Instance, firstLine)
}

// What the hub's work costs once a box has many turns behind it, in the agent's
// own run or in earlier ones. The store has one connection, so what takes long
// here holds up all boxes. It only measures, so nothing runs it by itself:
//
//	bazel test //internal/hub/boxes:boxes_test --test_env=NOCLIP_HISTORY=1 --test_arg=-test.run=TestHistoryCost --test_arg=-test.v --test_output=all --@rules_go//go/config:race=false
func TestHistoryCost(t *testing.T) {
	if os.Getenv("NOCLIP_HISTORY") == "" {
		t.Skip("opt-in measurement")
	}
	for _, here := range []bool{true, false} {
		p := newOutputPeer(t)
		ctx := t.Context()
		p.paired(t, "device")
		p.exec(t, "UPDATE box_processes SET startup='ready'")
		// The history fits in before what the test does.
		p.exec(t, `UPDATE meta SET v=1000000 WHERE k='send_version'`)
		p.exec(t, `UPDATE box_processes SET stdout_consumed=1000000,last_input_id=1000000`)
		p.exec(t, `UPDATE boxes SET last_request_id=1000000`)
		p.feed(t, startedFrame+resultFrame)
		var agent string
		check(t, p.db.DB.QueryRow("SELECT agent FROM box_drivers").Scan(&agent))
		b := p.want(t, p.b.ID, "running", 1, 1, p.b.Instance)
		have, rid := 0, 0
		for _, n := range []int{0, 5000, 50000} {
			if n > have {
				p.history(t, have, n, here)
			}
			have = n
			took := map[string]time.Duration{}
			g, first := &gate{eligible: claude.Eligible}, true
			var names []string
			op := func(name string, f func()) {
				at := time.Now()
				f()
				d := time.Since(at)
				if old, ok := took[name]; !ok {
					names = append(names, name)
					took[name] = d
				} else {
					took[name] = min(old, d)
				}
			}
			for range 5 {
				rid++
				s := prompt(b, p.k)
				s.Agent, s.RID = agent, testRID(rid)
				op("save a message", func() { p.admitted(t, s) })
				op("old holds", func() { check(t, p.dropHolds(ctx, p.b.ID)) })
				var heads []input
				op("the holds to send", func() {
					var err error
					heads, err = p.holdHeads(ctx, b)
					check(t, err)
				})
				var w input
				if first {
					op("may it go, at first", func() {
						check(t, p.db.Tx(ctx, func(c *sql.Conn) error { _, err := g.mayDispatch(ctx, c, heads[0], ""); return err }))
					})
					first = false
				}
				op("may it go, and save that", func() {
					var sent bool
					var err error
					w, sent, err = p.promote(ctx, heads[0], g)
					check(t, err)
					if !sent {
						t.Fatal("not sent")
					}
				})
				op("save the write's outcome", func() { check(t, p.settleInput(ctx, w, "written")) })
				turnStart := `{"type":"command_lifecycle","state":"started","command_uuid":"` + w.LineID + `"}` + "\n"
				op("a turn's start", func() { p.feed(t, turnStart) })
				op("the agent as listed", func() { _, err := readAgent(ctx, p.db, p.b.ID, agent); check(t, err) })
				op("a turn's end", func() { p.feed(t, resultFrame) })
				op("a look at the live agents", func() { _, err := p.r.liveAgents(ctx); check(t, err) })
				op("one message's state", func() { _, _, err := ReadSend(ctx, p.db, "device", s.RID); check(t, err) })
				op("the last 100 messages' states", func() { _, err := SendsSince(ctx, p.db, "device", 0, 100); check(t, err) })
				op("the messages since the last", func() {
					v, err := SendVersion(ctx, p.db, "device")
					check(t, err)
					_, err = SendsSince(ctx, p.db, "device", v-1, 100)
					check(t, err)
				})
				op("the box's work as it opens", func() { _, err := p.r.work(ctx, b); check(t, err) })
			}
			op("the run ends", func() {
				p.db.Tx(ctx, func(c *sql.Conn) error {
					check(t, endSends(context.Background(), c, p.k.Box, p.k.Instance, p.k.Job))
					return fmt.Errorf("back")
				})
			})
			for _, name := range names {
				t.Logf("%5d older turns, in this run %-5v: %-30s %8.2f ms", n, here, name, float64(took[name].Microseconds())/1000)
			}
		}
	}
}
