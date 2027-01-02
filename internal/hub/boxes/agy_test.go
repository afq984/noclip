package boxes

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
)

const acpCaps = `{"protocolVersion":1,"agentCapabilities":{"sessionCapabilities":{"resume":{}},"_meta":{"antigravity":{"systemPrompt":{"append":true}}}}}`

func acpReply(method, id, result string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":"%s:%s","result":%s}`+"\n", method, id, result)
}

// Share the Codex fixture's insistence on exact replay of every read.
func newAgyPeer(t *testing.T) *codexPeer {
	t.Helper()
	f := newFixture(t)
	return agyPeer(t, f, f.live(t, "i"))
}

func agyPeer(t *testing.T, f *fixture, b box) *codexPeer {
	t.Helper()
	i := startIntent{Source: "device", Key: "new", Kind: "agent", Agent: "x", Harness: "agy", Operation: "create"}
	s := f.plan(t, b, i, 1)
	s.Starter, s.StockVersion, s.Resolved = "owner", 2, startChoices{Folder: "/work", Mode: "default", Model: "default"}
	check(t, f.saveStart(t.Context(), s, s.Pending))
	check(t, f.settleStart(t.Context(), s.startKey, "started", 1))
	return &codexPeer{fixture: f, b: b, k: child{s.startKey, 1}, l: localRecords{db: f.db, id: b.ID, runtime: paths.RuntimeDir}}
}

func saveAgyStep(t *testing.T, f *fixture, k child, kind string) input {
	t.Helper()
	q := stepOf(k, kind)
	id := adapter.LineID(k.Box, q.Source, q.Key)
	w, send, err := f.saveLine(t.Context(), k, q, nil, func() (inputLine, error) {
		if kind == "handshake" {
			return agyLine(agy.InitializeLine(id))
		}
		return agyLine(agy.SessionLine(id, agy.Start{Folder: "/work", Instructions: "stock"}, agy.Capabilities{Append: true}))
	})
	check(t, err)
	if !send {
		t.Fatal("no step", kind)
	}
	return w
}

func TestAgySteps(t *testing.T) {
	for _, before := range []bool{true, false} {
		p := newAgyPeer(t)
		for _, kind := range []string{"handshake", "session"} {
			w := saveAgyStep(t, p.fixture, p.k, kind)
			reply := acpReply("initialize", w.LineID, acpCaps)
			if kind == "session" {
				reply = acpReply("session/new", w.LineID, `{"sessionId":"`+thread1+`"}`)
			}
			if before {
				p.writes(t, p.k, reply)
			} else {
				check(t, p.settleInput(t.Context(), w, client.Written))
			}
			p.status(t, p.k, "waiting/open")
			p.reopen(t)
			p.l.db = p.db
			if before {
				check(t, p.settleInput(t.Context(), w, client.Written))
			} else {
				p.writes(t, p.k, reply)
			}
		}
		p.reads(t, p.k, thread1, "", "")
		p.status(t, p.k, "ready/open")
	}
	for _, bad := range []string{"no_append", "wrong-id", "wrong-method", "duplicate"} {
		t.Run(bad, func(t *testing.T) {
			p := newAgyPeer(t)
			w := saveAgyStep(t, p.fixture, p.k, "handshake")
			check(t, p.settleInput(t.Context(), w, client.Written))
			want := "unmatched_reply"
			switch bad {
			case "no_append":
				p.writes(t, p.k, acpReply("initialize", w.LineID, `{"protocolVersion":1}`))
				want = bad
			case "wrong-id":
				p.writes(t, p.k, acpReply("initialize", firstLine, acpCaps))
			case "wrong-method":
				p.writes(t, p.k, acpReply("initialize", w.LineID, acpCaps))
				w = saveAgyStep(t, p.fixture, p.k, "session")
				p.writes(t, p.k, acpReply("session/resume", w.LineID, `{"sessionId":"`+thread1+`"}`))
			case "duplicate":
				reply := acpReply("initialize", w.LineID, acpCaps)
				p.writes(t, p.k, reply+reply)
				want = "duplicate_reply"
			}
			p.status(t, p.k, "failed/closing")
			p.reads(t, p.k, "", "", want)
		})
	}
}

// Produce the reservation a later hub leaves at Write. There is deliberately
// no prompt dispatcher in the hidden installation.
func reserveAgy(t *testing.T, f *fixture, k child, session string) input {
	t.Helper()
	return reserveAgyText(t, f, k, session, message("from-later-hub-"+k.Job), "hello")
}

func reserveAgyText(t *testing.T, f *fixture, k child, session string, q request, text string) input {
	t.Helper()
	line, err := agyLine(agy.PromptLine(adapter.LineID(k.Box, q.Source, q.Key), session, text))
	check(t, err)
	w := input{child: k, request: q, inputLine: line, State: "dispatched", LineBytes: len(line.Body), digest: promptDigest([]promptBlock{{Kind: "text", Data: []byte(text)}})}
	ctx := t.Context()
	check(t, f.db.Tx(ctx, func(c *sql.Conn) error {
		if err := insertRequest(ctx, c, &w); err != nil {
			return err
		}
		if err := c.QueryRowContext(ctx, `UPDATE box_processes SET last_input_id=last_input_id+1
			WHERE box=? AND instance=? AND process=? RETURNING last_input_id`, k.Box, k.Instance, k.Process).Scan(&w.InputID); err != nil {
			return err
		}
		if err := changeOne(ctx, c, "INSERT INTO box_inputs(box,instance,process,input_id,source,request_key) VALUES(?,?,?,?,?,?)", k.Box, k.Instance, k.Process, w.InputID, w.Source, w.Key); err != nil {
			return err
		}
		if err := changeOne(ctx, c, "INSERT INTO agy_prompts(box,hub_id) VALUES(?,?)", k.Box, w.HubID); err != nil {
			return err
		}
		return changeOne(ctx, c, "UPDATE box_drivers SET turn=? WHERE box=? AND job=? AND turn IS NULL", w.LineID, k.Box, k.Job)
	}))
	w.Outcome = "pending"
	return w
}

func openAgy(t *testing.T) (*codexPeer, input) {
	t.Helper()
	p := newAgyPeer(t)
	check(t, p.claim(t, p.k.startKey, thread1))
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	return p, reserveAgy(t, p.fixture, p.k, thread1)
}

func TestAgyResult(t *testing.T) {
	for reason, status := range map[string]string{"end_turn": "completed", "cancelled": "interrupted", "refusal": "failed", "max_tokens": "failed", "max_turn_requests": "failed", "rpc": "failed"} {
		t.Run(reason, func(t *testing.T) {
			p, w := openAgy(t)
			line := acpReply("session/prompt", w.LineID, `{"stopReason":"`+reason+`"}`)
			if reason == "rpc" {
				line = `{"jsonrpc":"2.0","id":"session/prompt:` + w.LineID + `","error":{"code":-1,"message":"no"}}` + "\n"
			}
			// A server request reusing the ID is no reply. A late chunk doesn't reopen the turn.
			p.writes(t, p.k, `{"jsonrpc":"2.0","method":"unknown","id":"session/prompt:`+w.LineID+`"}`+"\n")
			p.reads(t, p.k, thread1, w.LineID, "")
			p.writes(t, p.k, line, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"`+thread1+`","update":{"sessionUpdate":"agent_message_chunk"}}}`+"\n")
			check(t, p.settleInput(t.Context(), w, client.Written))
			p.reads(t, p.k, thread1, "", "")
			var b []byte
			check(t, p.db.DB.QueryRow("SELECT payload FROM box_events WHERE kind='result' AND decision='applied' AND matched_hub_id=?", w.HubID).Scan(&b))
			var result struct{ Status, StopReason string }
			check(t, json.Unmarshal(b, &result))
			if result.Status != status || reason != "rpc" && result.StopReason != reason {
				t.Fatal(result)
			}
			turns, err := ReadTurns(t.Context(), p.db, w.Box, w.Job, 1)
			check(t, err)
			if turns.Last != map[string]string{"completed": "done", "interrupted": "interrupted", "failed": "failed"}[status] {
				t.Fatal(turns)
			}
		})
	}
	for _, how := range []string{"wrong", "unknown", "damaged", "gap", "retired"} {
		t.Run(how, func(t *testing.T) {
			p, w := openAgy(t)
			want := map[string]string{"wrong": "unmatched_reply", "unknown": "stop_reason", "damaged": "malformed", "gap": "gap"}[how]
			switch how {
			case "wrong":
				p.writes(t, p.k, acpReply("session/prompt", firstLine, `{"stopReason":"end_turn"}`))
			case "unknown":
				p.writes(t, p.k, acpReply("session/prompt", w.LineID, `{"stopReason":"new"}`))
			case "damaged":
				p.writes(t, p.k, "{\n")
			case "gap":
				check(t, p.observe(t.Context(), p.k, p.point(t, p.k), prefix{}, prefix{}, decoder{}, streamRange{Stream: "stdout", Code: "gap"}))
			case "retired":
				check(t, p.ended(t.Context(), p.b, "stopped", false))
				d, err := p.loadDriver(t.Context(), w.Box, "x")
				if err != nil || d.ResumeTurn != w.LineID || d.ResumeJob != w.Job {
					t.Fatal(d, err)
				}
				return
			}
			p.reads(t, p.k, thread1, w.LineID, want)
			if how == "wrong" {
				a, err := readAgent(t.Context(), p.db, p.b.ID, "x")
				check(t, err)
				if a.Driver.CutOff != "" || a.Driver.State != "live" {
					t.Fatal(a.Driver)
				}
			}
			in, err := p.l.outputStart(t.Context(), p.k)
			check(t, err)
			in.Stdout = []byte(acpReply("session/prompt", w.LineID, `{"stopReason":"end_turn"}`))
			d, err := codecs[in.Harness].decode(in)
			check(t, err)
			refused(t, "late result", p.l.commitOutput(t.Context(), p.k, in, d))
			p.reads(t, p.k, thread1, w.LineID, want)
		})
	}
}

func TestAgySettlement(t *testing.T) {
	hidesAgy(t) // else a message that came back goes again at once
	for _, how := range []string{"unwritten", "unknown", "contradiction", "linked"} {
		t.Run(how, func(t *testing.T) {
			p, w := openAgy(t)
			want, turn, fault, outcome := "dispatched", w.LineID, "", client.NotWritten
			switch how {
			case "unwritten":
				p.exec(t, "CREATE TRIGGER fail BEFORE UPDATE OF state ON box_requests BEGIN SELECT RAISE(ABORT,'cut'); END")
				refused(t, "torn takeback", p.settleInput(t.Context(), w, outcome))
				p.reads(t, p.k, thread1, w.LineID, "")
				p.exec(t, "DROP TRIGGER fail")
				want, turn = "held", ""
			case "unknown":
				outcome = client.Unknown
			case "contradiction":
				p.writes(t, p.k, acpReply("session/prompt", w.LineID, `{"stopReason":"end_turn"}`))
				turn, fault = "", "write_conflict"
			case "linked":
				p.exec(t, "UPDATE agy_prompts SET session='s',message='step-1',trajectory='a',turn='t',idx=0,key='k',line=?", w.LineID)
				fault = "write_conflict"
			}
			check(t, p.settleInput(t.Context(), w, outcome))
			p.reopen(t)
			p.reads(t, p.k, thread1, turn, fault)
			got, err := loadInput(t.Context(), p.db.DB, p.k, w.request)
			check(t, err)
			if got.State != want {
				t.Fatal(got)
			}
			if want == "held" {
				if got.heldText() != "hello" {
					t.Fatal("lost the returned prompt")
				}
				if count(t, p.db, "agy_prompts") != 0 {
					t.Fatal("old evidence")
				}
				if _, send, err := p.promote(t.Context(), got, &gate{}); send || err != nil {
					t.Fatal(send, err)
				}
			}
		})
	}
}

func TestAgyRefusalSettlement(t *testing.T) {
	p := newAgyPeer(t)
	k, ctx := p.k, t.Context()
	w := saveAgyStep(t, p.fixture, k, "handshake")
	check(t, p.settleInput(ctx, w, client.Written))
	req := `{"jsonrpc":"2.0","id":7,"method":"unsupported","params":{"sessionId":"foreign"}}` + "\n"
	p.writes(t, k, req+req)
	for i, outcome := range []client.Outcome{client.NotWritten, client.Written, client.Unknown} {
		ask, ok, err := p.owedRefusal(ctx, k)
		if !ok || err != nil || ask.tries != []int{0, 1, 0}[i] || ask.method != "unsupported" {
			t.Fatal(ask, ok, err)
		}
		line, err := refusal(k, ask)
		check(t, err)
		w, send, err := p.recordInput(ctx, line, false)
		if !send || err != nil || w.InputID != uint64(i+2) {
			t.Fatal(w, err)
		}
		p.reopen(t)
		if next, ok, err := p.owedRefusal(ctx, k); err != nil || ok && next.key == ask.key {
			t.Fatal("retried a pending refusal", ok, err)
		}
		check(t, p.settleInput(ctx, w, outcome))
	}
	if _, ok, err := p.owedRefusal(ctx, k); err != nil || ok {
		t.Fatal("retried an uncertain refusal", ok, err)
	}
	p.status(t, k, "failed/closing")
}

// Stop can arrive before the hidden hub has settled an agent's message.
// Its sender still hears which words failed to reach the recipient.
func TestAgyUndelivered(t *testing.T) {
	p := newAgyPeer(t)
	ctx := t.Context()
	check(t, p.claim(t, p.k.startKey, thread1))
	sender := p.claude(t, p.b, "sender", 2)
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	const text = "What about <this>?\nTwo lines."
	q := request{Source: agentSource + "sender", Key: "agent-message", Kind: "message"}
	w := reserveAgyText(t, p.fixture, p.k, thread1, q, heading("another agent", "sender", "")+quote(text))
	check(t, p.finishInput(ctx, w, client.NotWritten, false, true))
	got, err := p.inputs(ctx, " WHERE r.box=? AND r.job=? AND r.state='held'", sender.Box, sender.Job)
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	if said, ok := underNotice(got[0].heldText(), "x"); !ok || said != text {
		t.Fatal(got[0].heldText())
	}
}

func TestAgyReplacement(t *testing.T) {
	ctx := t.Context()
	p, w := openAgy(t)
	p.holdFor(t, p.k, "x", "queued after the uncertain write")
	check(t, p.ended(ctx, p.b, "replacement", true))
	p.reopen(t)
	b := p.want(t, p.b.ID, "starting", 1, 1, "")
	check(t, p.running(ctx, b, "next", 1))
	b = p.want(t, b.ID, "running", 1, 1, "next")
	// Even if the new relay reuses the old process number, neither
	// message can follow it there or be put back by a late query.
	p.claude(t, b, "another", 1)
	refused(t, "old query", p.settleInput(ctx, w, client.NotWritten))
	got, err := loadInput(ctx, p.db.DB, w.child, w.request)
	if err != nil || got.Outcome != client.Unknown || got.Body != nil {
		t.Fatal(got, err)
	}
	d, err := p.loadDriver(ctx, b.ID, "x")
	if err != nil || d.Disposition != "ended" || d.Session != thread1 || d.ResumeJob != w.Job || d.ResumeTurn != w.LineID {
		t.Fatal(d, err)
	}
	if heads, err := p.holdHeads(ctx, b); err != nil || len(heads) != 0 {
		t.Fatal(heads, err)
	}
}

// Leave a ready agent with a prompt returned by a later hub.
func heldAgy(t *testing.T, p *codexPeer) input {
	t.Helper()
	check(t, p.claim(t, p.k.startKey, thread1))
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	w := reserveAgy(t, p.fixture, p.k, thread1)
	check(t, p.settleInput(t.Context(), w, client.NotWritten))
	heads, err := p.holdHeads(t.Context(), p.b)
	check(t, err)
	if len(heads) != 1 || heads[0].HubID != w.HubID {
		t.Fatal(heads)
	}
	return heads[0]
}

func TestAgyHiddenDelivery(t *testing.T) {
	hidesAgy(t)
	m, f := manager(t)
	b, _ := f.peer(t, m)
	x := &liveLoop{router: getRouter(t, m, b), m: m}
	admit(x.router)
	w := heldAgy(t, agyPeer(t, f, b))
	all, err := x.liveAgents(t.Context())
	check(t, err)
	check(t, x.deliver(t.Context(), all))
	x.beside.Wait()
	if x.gates[w.Process] != nil {
		t.Error("delivery tried to dispatch a hidden agent's prompt")
	}
	heads, err := f.holdHeads(t.Context(), b)
	check(t, err)
	if len(heads) != 1 || heads[0].HubID != w.HubID {
		t.Fatal(heads)
	}
}

// A dispatcher can be installed before starts and messages are offered.
func TestAgyHiddenAllocation(t *testing.T) {
	hidesAgy(t)
	p := newAgyPeer(t)
	w := heldAgy(t, p)
	was := codecs["agy"]
	t.Cleanup(func() { codecs["agy"] = was })
	c := was
	c.dispatch = func(context.Context, *sql.Conn, *gate, *input, string) (bool, error) {
		return true, nil
	}
	codecs["agy"] = c
	got, send, err := p.promote(t.Context(), w, &gate{})
	check(t, err)
	if send || got.State != "held" || count(t, p.db, "box_inputs") != 0 {
		t.Errorf("hidden allocation sent=%v state=%s input=%d", send, got.State, got.InputID)
	}
}

// A reply can name a saved line without that line being the hub's startup
// request. Keep the ID consistent with the source and key except in the ID case.
func TestAgyStartIdentity(t *testing.T) {
	for _, bad := range []string{"source", "key", "id"} {
		t.Run(bad, func(t *testing.T) {
			p := newAgyPeer(t)
			q := stepOf(p.k, "handshake")
			switch bad {
			case "source":
				q.Source = "device"
			case "key":
				q.Key += "-other"
			}
			id := adapter.LineID(p.k.Box, q.Source, q.Key)
			if bad == "id" {
				id = firstLine
			}
			line, err := agyLine(agy.InitializeLine(id))
			check(t, err)
			w := input{child: p.k, request: q, inputLine: line, LineBytes: len(line.Body), State: "dispatched"}
			ctx := t.Context()
			check(t, p.db.Tx(ctx, func(c *sql.Conn) error {
				if err := insertRequest(ctx, c, &w); err != nil {
					return err
				}
				return changeOne(ctx, c, "INSERT INTO box_inputs(box,instance,process,input_id,source,request_key,outcome) VALUES(?,?,?,1,?,?,'written')",
					w.Box, w.Instance, w.Process, w.Source, w.Key)
			}))
			p.writes(t, p.k, acpReply("initialize", id, acpCaps))
			p.reads(t, p.k, "", "", "unmatched_reply")
		})
	}
}

func TestAgySettlementEarlierVersion(t *testing.T) {
	p, w := openAgy(t)
	p.exec(t, "UPDATE box_requests SET line_version='earlier' WHERE hub_id=?", w.HubID)
	check(t, p.settleInput(t.Context(), w, client.NotWritten))
	p.reads(t, p.k, thread1, "", "")
	got, err := loadInput(t.Context(), p.db.DB, p.k, w.request)
	check(t, err)
	if got.State != "held" || count(t, p.db, "agy_prompts") != 0 {
		t.Fatal("failed to undo earlier prompt", got)
	}
}
