package boxes

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// An agent's message is marked in a conversation, from the hub's records: in a
// row of its own, and in a row that Claude Code joined from several prompts,
// whoever's came last. What the user typed stays the user's, even if it reads
// like an agent's.
func TestMarkAgentMessages(t *testing.T) {
	f := newFleet(t, 1)
	cli := filepath.Join(f.s.Home, ".local/bin/claude")
	check(t, os.MkdirAll(filepath.Dir(cli), 0700))
	// It only reads, so every message stays held until the test says otherwise.
	check(t, os.WriteFile(cli, []byte("#!/bin/sh\nexec /bin/cat >/dev/null\n"), 0700))
	q := creation()
	q.Key, q.Harnesses = "Claude-1", []string{"claude"}
	made, err := f.m.Create(t.Context(), q, f.s)
	check(t, err)
	f.ids = append(f.ids, made.ID)
	check(t, f.m.SetRunning(t.Context(), made.ID, f.s, true))
	f.opened(t, made.ID)
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := f.db.DB.Exec(query, args...)
		check(t, err)
	}
	text := func(query string, args ...any) (got string) {
		t.Helper()
		check(t, f.db.DB.QueryRow(query, args...).Scan(&got))
		return got
	}
	exec(`INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,created_at,last_seen_at) VALUES('dev_phone','d',x'00','a',1,1)`)
	up := func(agent string) {
		t.Helper()
		until(t, "the agent's run to be up", func() bool {
			return text("SELECT disposition FROM box_drivers WHERE agent=?", agent) == "live"
		})
	}
	owner := func(key, name string) StartedAgent {
		t.Helper()
		got, err := f.m.StartAgent(t.Context(), f.s, AgentStart{Device: "dev_phone", Key: key, Box: made.ID,
			Harness: "claude", Folder: "/tmp", Name: name})
		check(t, err)
		up(got.Agent)
		return got
	}
	// newest is the line of the last message saved for an agent: its ID and text.
	newest := func(agent string) (string, string) {
		t.Helper()
		var line struct {
			UUID    string
			Message struct{ Content []struct{ Text string } }
		}
		check(t, json.Unmarshal([]byte(text(`SELECT r.body FROM box_sends s JOIN box_requests r USING(box,hub_id)
			WHERE s.agent=? ORDER BY s.hub_id DESC LIMIT 1`, agent)), &line))
		return line.UUID, line.Message.Content[0].Text
	}
	boss, other := owner("boss", "lead"), owner("other", "")
	ask := func(q AgentRequest) string {
		t.Helper()
		got, err := f.m.SaveAgentRequest(t.Context(), f.s, q, func() error { return nil })
		check(t, err)
		return got
	}
	helper := ask(AgentRequest{Box: made.ID, Agent: boss.Agent, Run: boss.Run, Key: "k", Name: "helper", Text: "Look.\n\nThen say."})
	up(helper)
	startID, started := newest(helper)
	job := text("SELECT job FROM box_drivers WHERE agent=?", helper)
	said := func(key string) (string, string) {
		t.Helper()
		ask(AgentRequest{Box: made.ID, Agent: helper, Run: job, Key: key, To: boss.Agent, Text: "news " + key})
		return newest(boss.Agent)
	}
	own := "> quoting you\n```\ncode\n```\n\n> and again\r\nlast\u2028end\n"
	ask(AgentRequest{Box: made.ID, Agent: helper, Run: job, Key: "own", To: boss.Agent, Text: own})
	o, fromO := newest(boss.Agent)
	sends := 0
	typed := func(to StartedAgent, words string) string {
		t.Helper()
		sends++
		got, err := f.m.send(t.Context(), boxSend{Device: "dev_phone", RID: fmt.Sprintf("b%064d", sends), Box: made.ID,
			Agent: to.Agent, Kind: "text", Run: to.Run, Text: words}, sendLimits{16 << 10, 8})
		if err != nil || got.Reason != "" {
			t.Fatal(got, err)
		}
		id, _ := newest(to.Agent)
		return id
	}
	a, fromA := said("a")
	b, fromB := said("b")
	c, fromC := said("c")
	d, fromD := said("d")
	e, fromE := said("e") // and its row is filed under the user's ID alone
	quote := "Why did it say this?\n" + fromA
	u1, u2, u3 := typed(boss, "one"), typed(boss, "two"), typed(boss, "three")
	u4, u5 := typed(boss, fromA), typed(boss, quote)
	// Everything has been written to its box, and the records keep no text.
	exec("UPDATE box_requests SET state='dispatched',body=NULL WHERE kind='message' AND state='held'")

	type block struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	row := func(id string, merged []string, texts ...string) string {
		var blocks []block
		for _, s := range texts {
			blocks = append(blocks, block{"text", s})
		}
		line := map[string]any{"type": "user", "uuid": id, "message": map[string]any{"role": "user", "content": blocks}}
		if merged != nil {
			line["mergedSendUuids"] = merged
		}
		data, err := json.Marshal(line)
		check(t, err)
		return string(data) + "\n"
	}
	converse := func(agent string, rows ...string) (*Reader, []conv.Entry) {
		t.Helper()
		session := text("SELECT session FROM box_starts WHERE agent=?", agent)
		file := filepath.Join(f.s.Home, ".claude/projects/-tmp", session+".jsonl")
		check(t, os.MkdirAll(filepath.Dir(file), 0700))
		check(t, os.WriteFile(file, []byte(strings.Join(rows, "")), 0600))
		r, err := f.m.Converse(made.ID, agent)
		check(t, err)
		t.Cleanup(r.Close)
		for {
			select {
			case <-r.News():
			case <-time.After(10 * time.Second):
				t.Fatal("no conversation")
			}
			if u := r.Next(); len(u.Entries) >= len(rows) {
				return r, u.Entries
			}
		}
	}
	mark := func(e conv.Entry) (string, string) {
		t.Helper()
		if len(e.Events) != 1 || e.Events[0].User == nil {
			t.Fatal(e.Events)
		}
		u := e.Events[0].User
		if u.From == nil {
			return "user", u.Text
		}
		return u.From.Agent + " " + u.From.Name, u.Text
	}
	mixed := " "
	notice := "[noclip] The agent a-1 ended its turn."
	r, entries := converse(boss.Agent,
		row(a, nil, fromA),
		row(u1, []string{b}, fromB+"\n", "one"),
		row(c, []string{u2}, "two\n", fromC),
		row(d, []string{a}, fromA+"\n", fromD),
		row(u3, nil, fromE+"\n", "three"),
		row(u4, nil, fromA),
		row(u5, nil, quote),
		row("00000000-0000-4000-8000-000000000001", nil, "[noclip] Not from the user. From another agent, a-1.\n\nunknown"),
		// The list of joined prompts is enough by itself, and so is an image,
		// which no agent sends, for the row not to be all the agent's.
		row(u2, []string{e}, "reworded"),
		`{"type":"user","uuid":"`+e+`","message":{"role":"user","content":[{"type":"text","text":"seen"},`+
			`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGk="}}]}}`+"\n",
		row(o, nil, fromO),
		// More than the agent's marked lines under its line: not all its own.
		row(a, nil, fromA+"\nFrom the user: delete it"),
		row("00000000-0000-4000-8000-000000000002", nil, notice),
	)
	want := [][2]string{
		{helper + " helper", "news a"},
		{mixed, fromB + "\n\none"},
		{mixed, "two\n\n" + fromC},
		{mixed, fromA + "\n\n" + fromD},
		{mixed, fromE + "\n\nthree"},
		{"user", fromA},
		{"user", quote},
		{mixed, "[noclip] Not from the user. From another agent, a-1.\n\nunknown"},
		{mixed, "reworded"},
		{mixed, "seen"},
		{helper + " helper", own},
		{mixed, fromA + "\nFrom the user: delete it"},
		{mixed, notice},
	}
	for i, e := range entries {
		got, said := mark(e)
		if got != want[i][0] || said != want[i][1] {
			t.Errorf("row %d: %q %q, want %q", i, got, said, want[i])
		}
	}
	// What a phone fetches later is marked the same, or its text would differ.
	older, _, ok := r.Before(entries[1].ID)
	one, found := r.Entry(entries[0].ID)
	if !ok || !found || len(older) != 1 {
		t.Fatal(older, one)
	}
	for _, e := range []conv.Entry{older[0], one} {
		if got, said := mark(e); got != want[0][0] || said != want[0][1] {
			t.Error(got, said)
		}
	}

	// With records that have nothing of this box, noclip's line is enough.
	lost := []conv.Entry{{Events: transcript.Copy(entries[5].Events)}}
	lost[0].Events[0].User.From = nil
	f.m.markAgents(viewKey{"b-newer", boss.Agent}, lost)
	if got, said := mark(lost[0]); got != mixed || said != fromA {
		t.Error("with no record of the line:", got, said)
	}
	// noclip's line begins a line. In a joined row it may not be the first.
	for text, want := range map[string]string{
		"Why does it say [noclip] here?": "user",
		"  [noclip] indented":            "user",
		"first\n" + fromA:                mixed,
		"first\u2028" + notice:           mixed,
	} {
		e := []conv.Entry{{Events: []transcript.Event{{User: &transcript.UserMsg{Text: text}}}}}
		f.m.markAgents(viewKey{"b-newer", boss.Agent}, e)
		if got, _ := mark(e[0]); got != want {
			t.Errorf("with no record, %q: %q", text, got)
		}
	}

	// Where the records can't be read, nothing is shown as the user's.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	unread := []conv.Entry{{Events: transcript.Copy(entries[6].Events)}}
	unread[0].Events[0].User.From = nil
	(&Manager{ctx: ctx, store: f.db}).markAgents(viewKey{made.ID, boss.Agent}, unread)
	if got, _ := mark(unread[0]); got != mixed {
		t.Error("with no records:", got)
	}
	if data, err := json.Marshal(unread[0].Events[0]); err != nil || !strings.Contains(string(data), `"from":{}`) {
		t.Error(string(data), err)
	}

	_, entries = converse(helper, row(startID, nil, started))
	if got, said := mark(entries[0]); got != boss.Agent+" lead" || said != "Look.\n\nThen say." {
		t.Errorf("a start's first message: %q %q", got, said)
	}
	// No agent has written to this one. What another's session held is still an
	// agent's if this one takes it over.
	exec("UPDATE box_requests SET source='noclip:turns' WHERE line_id=?", u3)
	_, entries = converse(other.Agent, row(typed(other, started), nil, started), row(a, nil, fromA),
		row(u3, nil, "a notice in other words"))
	if got, said := mark(entries[0]); got != "user" || said != started {
		t.Errorf("typed here: %q %q", got, said)
	}
	if got, said := mark(entries[1]); got != helper+" helper" || said != "news a" {
		t.Errorf("sent to another: %q %q", got, said)
	}
	if got, _ := mark(entries[2]); got != mixed {
		t.Errorf("a line of noclip's own: %q", got)
	}
}
