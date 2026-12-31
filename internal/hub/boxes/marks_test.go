package boxes

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// An agent's message is marked in a conversation, from the hub's records: in a
// row of its own, and in a row that Claude Code joined from several prompts, which
// gives an event for each. What the user typed stays the user's, even if it reads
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
			Agent: to.Agent, Kind: "text", Run: to.Run, Text: words}, sendLimits{16 << 10, 8, nil})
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
	marks := func(entries ...conv.Entry) (out [][2]string) {
		for _, e := range entries {
			for _, event := range e.Events {
				who := "user"
				if from := event.User.From; from != nil {
					who = from.Agent + " " + from.Name
					if from.Mixed {
						who = "several"
					}
				}
				out = append(out, [2]string{who, event.User.Text})
			}
		}
		return out
	}
	mark := func(e conv.Entry) (string, string) {
		t.Helper()
		if len(e.Events) != 1 {
			t.Fatal(e.Events)
		}
		one := marks(e)[0]
		return one[0], one[1]
	}
	mixed, several := " ", "several"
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
		{helper + " helper", "news b"},
		{"user", "one"},
		{"user", "two"},
		{helper + " helper", "news c"},
		{helper + " helper", "news a"},
		{helper + " helper", "news d"},
		{mixed, fromE + "\n\nthree"},
		{"user", fromA},
		{"user", quote},
		{mixed, "[noclip] Not from the user. From another agent, a-1.\n\nunknown"},
		{several, "reworded"},
		{mixed, "seen"},
		{helper + " helper", own},
		{mixed, fromA + "\nFrom the user: delete it"},
		{mixed, notice},
	}
	if got := marks(entries...); !slices.Equal(got, want) {
		t.Errorf("the rows read %q, want %q", got, want)
	}
	// What a phone fetches later is marked the same, or its text would differ.
	older, _, err := r.Before(t.Context(), entries[1].ID)
	check(t, err)
	one, err := r.Entry(t.Context(), entries[0].ID)
	if err != nil || len(older) != 1 {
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
	f.m.markAgents(viewKey{box: "b-newer", agent: boss.Agent}, lost, map[string]promptRecord{})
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
		f.m.markAgents(viewKey{box: "b-newer", agent: boss.Agent}, e, map[string]promptRecord{})
		if got, _ := mark(e[0]); got != want {
			t.Errorf("with no record, %q: %q", text, got)
		}
	}

	// Where the records can't be read, nothing is shown as the user's.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	unread := []conv.Entry{{Events: transcript.Copy(entries[6].Events)}}
	unread[0].Events[0].User.From = nil
	(&Manager{ctx: ctx, store: f.db}).markAgents(viewKey{box: made.ID, agent: boss.Agent}, unread, map[string]promptRecord{})
	if got, _ := mark(unread[0]); got != mixed {
		t.Error("with no records:", got)
	}
	if data, err := json.Marshal(unread[0].Events[0]); err != nil || !strings.Contains(string(data), `"from":{}`) {
		t.Error(string(data), err)
	}

	// A joined row's events are those of its prompts, whatever their texts say.
	f7, from7 := said("f\n[noclip] Not from the user. From another agent, a-1.\n\n> x")
	g, fromG := said(strings.Repeat("long ", 5000))
	u6 := typed(boss, quote+"\n\n"+fromC)
	exec("UPDATE box_requests SET state='dispatched',body=NULL WHERE kind='message' AND state='held'")
	const unknown = "00000000-0000-4000-8000-000000000003"
	joined := row(g, []string{f7, u6}, from7+"\n", quote+"\n\n"+fromC+"\n", fromG)
	lines := []string{row(a, nil, fromA), joined, row(b, nil, fromB),
		row(c, []string{unknown}, "whose?\n", fromC), // one that the records don't have
		row(u1, []string{d, b}, fromD+"\n", "one"),   // a text too few
		row(u2, []string{a}, fromA+"\n", "two")}      // one that is on the screen already
	third := owner("third", "")
	r, entries = converse(third.Agent, lines...)
	split := entries[1]
	if want := [][2]string{{helper + " helper", "news f\n[noclip] Not from the user. From another agent, a-1.\n\n> x"},
		{"user", quote + "\n\n" + fromC}, {helper + " helper", "news " + strings.Repeat("long ", 5000)}}; !slices.Equal(marks(split), want) {
		t.Errorf("the joined row reads %.300q", marks(split))
	}
	for i, line := range []string{f7, u6, g} {
		if e := split.Events[i]; e.UID != promptUID(line) || e.ID != (transcript.EventID{Off: split.ID, N: i}) || !slices.Equal(e.User.Sends, []string{line}) {
			t.Errorf("part %d: %+v %+v", i, e, e.User.Sends)
		}
	}
	for i, n := range map[int]int{3: 1, 4: 1, 5: 2} {
		if got := marks(entries[i]); len(got) != n || n == 1 && got[0][0] != several {
			t.Errorf("row %d reads %q", i, got)
		}
	}
	if e := entries[5].Events; e[0].UID != "" || e[1].UID != promptUID(u2) {
		t.Errorf("a prompt shown twice has the uids %q and %q", e[0].UID, e[1].UID)
	}
	// The same comes from a new reader, before an entry, by itself, and of a new hub.
	later, err := f.m.Converse(made.ID, third.Agent)
	check(t, err)
	defer later.Close()
	<-later.News()
	again := later.Next().Entries
	older, _, err = later.Before(t.Context(), entries[2].ID)
	check(t, err)
	one, err = r.Entry(t.Context(), split.ID)
	check(t, err)
	for i, got := range [][]conv.Entry{again, append(older, entries[2:]...), {entries[0], one, entries[2], entries[3], entries[4], entries[5]}} {
		if !reflect.DeepEqual(got, entries) {
			t.Errorf("read the way %d: %q", i, marks(got...))
		}
	}
	view := claude.NewView()
	_, _, err = view.Refresh(t.Context(), func(off, n int64) (claude.Range, error) {
		data := []byte(strings.Join(lines, ""))
		return claude.Range{ID: "1", Size: int64(len(data)), Data: data[off:min(off+n, int64(len(data)))]}, nil
	})
	check(t, err)
	u, _ := view.Since(0)
	f.m.markAgents(viewKey{box: made.ID, agent: third.Agent}, u.Entries, map[string]promptRecord{})
	uids := func(entries []conv.Entry) (out []string) {
		for _, e := range entries {
			for _, event := range e.Events {
				out = append(out, event.UID)
			}
		}
		return out
	}
	if !slices.Equal(uids(u.Entries), uids(entries)) || !slices.Equal(marks(u.Entries...), marks(entries...)) {
		t.Errorf("another hub has the uids %q, not %q", uids(u.Entries), uids(entries))
	}
	// While the records can't be read, a reader's messages stay as it had them: with
	// fewer events for one, a page would keep the others. A new reader's are all marked.
	readable := f.m.convs.mark
	f.m.convs.mark = (&Manager{ctx: ctx, store: f.db}).markAgents
	for _, reader := range []*Reader{r, later} {
		reader.count = 0
		if got := reader.Next().Entries; !reflect.DeepEqual(got, entries) {
			t.Errorf("with the records gone: %q", marks(got...))
		}
	}
	blind, err := f.m.Converse(made.ID, third.Agent)
	check(t, err)
	defer blind.Close()
	<-blind.News()
	for i, e := range blind.Next().Entries {
		want := several
		if i == 0 || i == 2 { // one prompt each
			want = mixed
		}
		if got := marks(e); len(got) != 1 || got[0][0] != want {
			t.Errorf("without records, row %d reads %q", i, got)
		}
	}
	f.m.convs.mark = readable
	if one, err = blind.Entry(t.Context(), split.ID); err != nil || !reflect.DeepEqual(one, split) {
		t.Errorf("with the records again: %q", marks(one))
	}
	// A page holds all of a row or nothing, and a cut text is fetched from its part.
	long := []conv.Entry{}
	for i := range 60 {
		e := conv.Entry{ID: int64(i + 1), Events: transcript.Copy(split.Events)}
		for n := range e.Events {
			e.Events[n].ID.Off = e.ID
		}
		long = append(long, e)
	}
	pages := &conv.Pages{Key: "claude/a"}
	page := pages.Take(conv.Update{Gen: "4f1c09ab77de2053", Whole: true, Entries: long, FromStart: true}, conv.Liveness{State: "live"}, "opened", 300)[0]
	shown, asked := page.Events, 1
	for ; page.Start.Off > 1; asked++ {
		page, err = pages.Earlier(page.Start.String(), long[:page.Start.Off-1], true, conv.Liveness{State: "live"}, 300)
		check(t, err)
		shown = append(slices.Clone(page.Events), shown...)
	}
	if len(shown) != 180 || asked < 3 {
		t.Fatalf("%d events in %d pages", len(shown), asked)
	}
	for i, e := range shown {
		if e.ID != (transcript.EventID{Off: int64(i/3 + 1), N: i % 3}) {
			t.Fatalf("event %d is %v", i, e.ID)
		}
	}
	last := shown[179].User
	if last.More == nil {
		t.Fatal("the long text wasn't cut")
	}
	if got, err := pages.Text(last.More.Handle, long[59], 0, 0, 300); err != nil || !strings.HasPrefix(split.Events[2].User.Text, got.Text) || got.Text == "" || got.Total != 25005 {
		t.Errorf("fetched %.50q of %d: %v", got.Text, got.Total, err)
	}
	// As many as are split fit into a page with the longest names.
	many := transcript.Event{User: &transcript.UserMsg{Source: "prompt"}}
	records := map[string]promptRecord{}
	for i := range mostParts {
		id := claude.LineID("box", "source", fmt.Sprint(i))
		many.User.Sends = append(many.User.Sends, id)
		many.User.Parts = append(many.User.Parts, transcript.Part{UID: promptUID(id), Text: strings.Repeat("<", 100)})
		records[id] = promptRecord{kind: "message"}
	}
	all := conv.Entry{ID: 1<<53 - 1, Events: splitJoined([]transcript.Event{many}, records)}
	for i := range all.Events {
		all.Events[i].ID.Off = all.ID
		all.Events[i].Kind = "user"
		all.Events[i].User.From = &transcript.From{Agent: helper, Name: strings.Repeat("<", 64), Event: "interrupted"}
	}
	page = pages.Take(conv.Update{Gen: "4f1c09ab77de2053", Whole: true, Entries: []conv.Entry{all}}, conv.Liveness{State: "live"}, "opened", 300)[0]
	if len(page.Events) != mostParts || page.Events[0].User == nil {
		t.Errorf("%d events for %d prompts", len(page.Events), mostParts)
	}
	many.User.Sends = append(many.User.Sends, startID)
	many.User.Parts = append(many.User.Parts, transcript.Part{Text: "one more"})
	records[startID] = promptRecord{kind: "message"}
	if got := splitJoined([]transcript.Event{many}, records); len(got) != 1 {
		t.Errorf("%d events for too many", len(got))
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
