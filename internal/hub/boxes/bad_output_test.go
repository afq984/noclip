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

// Exercise the real decoder and the decision to close input together. The
// same wire shape must have the same consequences across harness updates.
func TestUnreadableLine(t *testing.T) {
	type example struct{ line, want string }
	for _, h := range []string{"claude", "codex", "agy"} {
		cases := []example{
			{" \t\r", "pass"}, {"", "pass"}, {"not JSON", "stop"}, {`[]`, "stop"}, {`null`, "stop"}, {`{"unfinished":`, "stop"},
			{`{"notice":"update available"}`, "pass"},
		}
		switch h {
		case "claude":
			cases = append(cases, example{` {"type":"result","is_error":"false"}`, "suspend"},
				example{`{"type":"control_response","response":{"request_id":{}}}`, "suspend"},
				example{`{"type":"control_cancel_request","request_ids":["a"]}`, "pass"},
				example{`{"type":"conversation_reset","trigger":"slash_clear","new_conversation_id":"` + secondLine + `"}`, "suspend"})
		case "codex":
			cases = append(cases, example{`{"method":"turn/started","params":{"threadId":"` + thread1 + `","turn":{"id":"one","status":{"type":"inProgress"}}}}`, "pass"},
				example{`{"method":"serverRequest/resolved","params":{}}`, "suspend"},
				example{`{"id":"turn/start:` + firstLine + `","error":{"code":"new"}}`, "suspend"},
				example{`{"id":{},"method":"future"}`, "suspend"})
		case "agy":
			cases = append(cases, example{strings.TrimSpace(acpReply("session/prompt", firstLine, `{"stopReason":{"type":"end_turn"}}`)), "suspend"},
				example{`{"jsonrpc":"2.0","id":"session/prompt:` + firstLine + `","error":{"code":-1}}`, "suspend"},
				example{`{"method":"notice"}`, "pass"})
		}
		for _, tc := range cases {
			t.Run(h+"/"+tc.want, func(t *testing.T) {
				var p *codexPeer
				switch h {
				case "claude":
					a := newOutputPeer(t)
					p = &codexPeer{fixture: a.fixture, b: a.b, k: a.k, l: a.r.local}
				case "codex":
					p = newCodexPeer(t, "attach", thread1)
				case "agy":
					p = newAgyPeer(t)
				}
				p.exec(t, "UPDATE box_processes SET startup='ready'")
				p.writes(t, p.k, tc.line+"\n")
				var got string
				check(t, p.db.DB.QueryRow(`SELECT CASE WHEN input_state!='open' THEN 'stop'
 WHEN EXISTS (SELECT 1 FROM box_stream_ranges WHERE kind='fault') THEN 'suspend'
 ELSE 'pass' END FROM box_processes`).Scan(&got))
				if got != tc.want {
					t.Errorf("%s: got %s, want %s", tc.line, got, tc.want)
				}
			})
		}
	}
}
