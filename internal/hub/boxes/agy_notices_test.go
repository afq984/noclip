package boxes

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
)

// agySays is a chunk of a message with this ID, or without one.
func agySays(id, text string) string {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": thread1,
		"update": map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": id, "content": map[string]string{"type": "text", "text": text}}}})
	return string(b) + "\n"
}

// The agent that started one of Antigravity's hears how each turn ended that not only the user
// wrote in. A question comes with how to answer it. If the user does, the end of that turn is told too.
func TestAgyNotices(t *testing.T) {
	noneLost(t)
	p := newAgyPeer(t)
	p.paired(t, "device")
	p.claude(t, p.b, "a", 2)
	check(t, p.claim(t, p.k.startKey, thread1))
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	p.exec(t, "UPDATE agent_starts SET starter='a' WHERE job='"+p.k.Job+"'")
	const (
		starter, user = "agent:a", "device"
		ends          = `{"stopReason":"end_turn"}`
		last          = " is every line that starts with >:\n\n> "
	)
	notices, turns := 0, 0
	turn := func(source, frames, result, want string) {
		t.Helper()
		turns++
		w, send, err := p.promote(t.Context(), p.holdFrom(t, source, fmt.Sprint("m", turns)), &gate{})
		if err != nil || !send {
			t.Fatal(send, err)
		}
		check(t, p.settleInput(t.Context(), w, client.Written))
		reply := acpReply("session/prompt", w.LineID, result)
		if strings.HasPrefix(result, "error") {
			reply = `{"jsonrpc":"2.0","id":"session/prompt:` + w.LineID + `","` + result + "}\n"
		}
		p.writes(t, p.k, frames+reply)
		if want != "" {
			notices++
		}
		if n := count(t, p.db, "box_requests WHERE request_key GLOB 'notice/*'"); n != notices {
			t.Fatalf("turn %d: %d notices, not %d", turns, n, notices)
		}
		var body []byte
		check(t, p.db.DB.QueryRow("SELECT body FROM box_requests WHERE request_key GLOB 'notice/*' ORDER BY hub_id DESC LIMIT 1").Scan(&body))
		if got := claude.LineText(body); want != "" && !strings.HasSuffix(got, " An agent you started "+want) {
			t.Errorf("turn %d: the starter hears %q, want %q", turns, got, want)
		}
	}
	turn(starter, agySays("step-1", "I'll look.")+agySays("step-3", "\nTwo")+agySays("step-3", "\nfaults."), ends,
		"ended its turn: x. Its last message"+last+"Two\n> faults.")
	turn(user, agySays("step-5", "For you."), ends, "")
	turn(starter, agySays("step-7", " \n"), ends, "ended its turn: x.")
	turn(starter, agySays("step-9", "a")+agySays("step-9", strings.Repeat("é", 20000))+agySays("step-9", "!"), ends,
		"ended its turn: x. Its last message, the first 16383 of its 40002 bytes,"+last+"a"+strings.Repeat("é", 8191))
	turn(starter, agySays("step-11", "So far"), `{"stopReason":"cancelled"}`, "was interrupted: x.")
	turn(starter, agySays("step-13", "So far"), `{"stopReason":"refusal"}`, "ended its turn with an error: x. The error"+last+"The model refused to go on.")
	if got, err := ReadTurns(t.Context(), p.db, p.b.ID, p.k.Job, 1); err != nil || got.Last != "failed" || got.Succeeded {
		t.Errorf("the app is told of a turn that went %+v (%v)", got, err)
	}
	turn(starter, agySays("step-14", "\n⚠ agent executor error: Error 429\n"), ends, "ended its turn with an error: x. The error"+last+"Error 429")
	if got, err := ReadTurns(t.Context(), p.db, p.b.ID, p.k.Job, 1); err != nil || got.Last != "failed" || got.Succeeded {
		t.Errorf("the app is told of a turn that the model's error ended %+v (%v)", got, err)
	}
	turn(starter, "", `error":{"code":-1,"message":"no credit"}`, "ended its turn with an error: x. The error"+last+"no credit")

	const question = "ended its turn with a question, which your next message to it answers: x. The question" + last + "Which color?\n> - [1] Blue"
	asks, answered := agyAsking+agySays("", "\nWhich color?\n- [1] Blue"), strings.Replace(agyAsking, "pending", "completed", 1)
	turn(starter, agySays("step-15", "I'll ask.")+asks, ends, question)
	turn(starter, answered+agySays("step-17", "One more.")+asks, ends, question)
	turn(user, answered+agySays("step-19", "Done."), ends, "ended its turn: x. Its last message"+last+"Done.")
	turn(user, asks, ends, "")
	turn(user, answered, ends, "")
}

func TestAgySteerNotice(t *testing.T) {
	noneLost(t)
	p := newAgyPeer(t)
	p.paired(t, "device")
	p.claude(t, p.b, "a", 2)
	check(t, p.claim(t, p.k.startKey, thread1))
	p.exec(t, "UPDATE box_processes SET startup='ready'")
	p.exec(t, "UPDATE agent_starts SET starter='a' WHERE job=?", p.k.Job)
	write := func(source, text string) string {
		w, send, err := p.promote(t.Context(), p.holdFrom(t, source, text), &gate{})
		if err != nil || !send {
			t.Fatal(send, err)
		}
		check(t, p.settleInput(t.Context(), w, client.Written))
		return acpReply("session/prompt", w.LineID, `{"stopReason":"end_turn"}`)
	}
	first := write("agent:a", "one")
	second := write("device", "two")
	p.writes(t, p.k, agySays("step-1", "partial")+first)
	const notices = "box_requests WHERE request_key GLOB 'notice/*'"
	if count(t, p.db, notices) != 0 {
		t.Fatal("premature notice")
	}
	p.writes(t, p.k, agySays("step-2", "final")+second)
	if count(t, p.db, notices) != 1 {
		t.Fatal("missing combined notice")
	}
	third := write("device", "three")
	fourth := write("agent:a", "four")
	p.writes(t, p.k, third)
	turns, err := ReadTurns(t.Context(), p.db, p.k.Box, p.k.Job, 1)
	check(t, err)
	if !turns.OpenUser {
		t.Fatal("lost the user's prompt during the steer")
	}
	p.writes(t, p.k, fourth)
	turns, err = ReadTurns(t.Context(), p.db, p.k.Box, p.k.Job, 1)
	check(t, err)
	if !turns.User || turns.OpenUser {
		t.Fatal("lost the user's prompt after the steer")
	}

}
