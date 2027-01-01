package boxes

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/changes"
	"github.com/afq984/noclip/internal/hub/history"
	"github.com/afq984/noclip/internal/msgwire"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/codex"
	"github.com/afq984/noclip/internal/transcript/conv"
)

func TestPresentChange(t *testing.T) {
	f := newTalkers(t)
	who := f.owner(t, "host", "home")
	other := f.owner(t, f.made, "away")
	q := msgwire.Request{Op: "present", Key: "one", Title: "First", Diff: []byte("--- one\n+++ two\n@@ -1 +1 @@\n-old\n+new\xff\n"),
		JJ: &msgwire.JJ{Commit: strings.Repeat("a", 40), Change: strings.Repeat("z", 32), Parents: []string{strings.Repeat("b", 40), strings.Repeat("c", 40)}}}
	ask := func(q msgwire.Request) msgwire.Answer { return f.request(t, "host", who, q) }
	for _, bad := range []msgwire.Request{
		{Op: "present", Key: "a", Title: "bad", Diff: []byte("garbage")},
		{Op: "present", Key: "a", Title: "bad\n", Diff: q.Diff},
		{Op: "present", Key: "a", Title: "bad", Diff: q.Diff, JJ: &msgwire.JJ{}},
		{Op: "present", Key: "a", Change: "c01", Diff: q.Diff},
		{Op: "present", Key: "a", Diff: q.Diff},
	} {
		if a := ask(bad); a.Error != "bad_request" {
			t.Fatal(a)
		}
	}
	exec := func(sql string, args ...any) { t.Helper(); _, err := f.db.DB.Exec(sql, args...); check(t, err) }
	exec("CREATE TRIGGER fail_diff BEFORE INSERT ON change_diffs BEGIN SELECT RAISE(ABORT,'full'); END")
	if a := ask(q); a.Error != msgwire.Unknown || count(t, f.db, "presented_changes") != 0 {
		t.Fatal(a)
	}
	exec("DROP TRIGGER fail_diff")
	checkAnswer := func(a msgwire.Answer, n int) {
		t.Helper()
		if !a.OK || a.Change != "c1" || a.Revision != n || a.Files != 1 || a.Added != 1 || a.Removed != 1 {
			t.Errorf("wanted revision %d, got %+v", n, a)
		}
	}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { checkAnswer(ask(q), 1) })
	}
	wg.Wait()
	next := q
	next.Key, next.Change, next.Title = "two", "c1", ""
	checkAnswer(ask(next), 2)
	checkAnswer(ask(q), 1)
	var raw, source, title, agent, run, harness string
	check(t, f.db.DB.QueryRow(`SELECT diff,jj,title,agent,run,harness FROM change_revisions JOIN change_diffs USING(accepted) WHERE revision=2`).Scan(&raw, &source, &title, &agent, &run, &harness))
	ids, _ := json.Marshal(q.JJ)
	if raw != string(q.Diff) || source != string(ids) || title != q.Title || agent != who.Agent || run != who.Run || harness != "claude" {
		t.Fatal(raw, source, title, agent, run, harness)
	}
	next.Title = "Different"
	if a := ask(next); a.Error != "bad_request" {
		t.Fatal(a)
	}
	// Fill the accounting column without writing a hundred MiB of test data.
	exec("UPDATE change_revisions SET bytes=1048576")
	exec(`WITH RECURSIVE n(i) AS (VALUES(3) UNION ALL SELECT i+1 FROM n WHERE i<100)
 INSERT INTO change_revisions(box,number,revision,agent,run,harness,request_key,digest,title,at,files,added,removed,bytes,parser)
 SELECT 'host',1,i,'a','r','codex',cast(i as text),zeroblob(32),'t',1,1,1,0,1048576,1 FROM n`)
	checkAnswer(ask(q), 1)
	next.Key = "three"
	if a := ask(next); a.Error != "limit" || !strings.Contains(a.Message, "a box, or Host, keeps up to 100 MiB") {
		t.Fatal(a)
	}
	// Host's are full, which says nothing of a box's.
	mine := msgwire.Request{Op: "present", Key: "room", Title: "Mine", Diff: q.Diff}
	if a := f.request(t, f.made, other, mine); !a.OK {
		t.Fatal(a)
	}
	exec("DELETE FROM change_revisions; UPDATE presented_changes SET deleted=1")
	if a := ask(next); a.Error != "not_found" {
		t.Fatal(a)
	}
	if a := ask(q); !a.OK || a.Change != "c2" || a.Revision != 1 {
		t.Fatal(a)
	}
	code, out, errs := f.command(t, who, string(q.Diff), "present", "--change", "c2")
	if code != 0 || !strings.Contains(out, "Presented change c2, revision 2") {
		t.Fatal(code, out, errs)
	}
	for _, table := range []string{"change_revisions", "change_diffs"} {
		if n := count(t, f.db, table); n != 2 {
			t.Fatal(table, n)
		}
	}
}

// An agent may go on with another's change, and is told whose the earlier
// revisions are. One that took over a conversation goes on with its own.
func TestPresentOnAnothersChange(t *testing.T) {
	f := newTalkers(t)
	first, second, third := f.owner(t, "host", "first"), f.owner(t, "host", "second"), f.owner(t, "host", "third")
	q := msgwire.Request{Op: "present", Key: "k", Title: "Start page", Diff: []byte("--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\n")}
	present := func(who StartedAgent, key, change string, rev int, others ...int) {
		t.Helper()
		q.Key, q.Change = key, change
		for range 2 { // the same again gives the same
			if a := f.request(t, "host", who, q); !a.OK || a.Revision != rev || !slices.Equal(a.Others, others) || a.Several != (who == third) {
				t.Fatalf("%+v", a)
			}
		}
	}
	present(first, "one", "", 1)
	present(second, "one", "c1", 2, 1)
	present(first, "two", "c1", 3, 2)
	present(second, "two", "c1", 4, 1, 3)
	present(second, "one", "c1", 2, 1) // sent again, it knows no later one
	_, out, _ := f.command(t, second, string(q.Diff), "present", "--change", "c1")
	if _, said, _ := strings.Cut(out, "\n"); said != "Revisions 1 and 3 are another agent's.\n" {
		t.Fatal(out)
	}
	present(first, "three", "c1", 6, 2, 4, 5)
	present(third, "one", "c1", 7, 1, 2, 3, 4, 5, 6)
	_, out, _ = f.command(t, third, string(q.Diff), "present", "--change", "c1")
	if _, said, _ := strings.Cut(out, "\n"); said != "Revisions 1–6 are other agents'.\n" {
		t.Fatal(out)
	}
	_, err := f.db.DB.Exec("DELETE FROM change_revisions WHERE agent=?", third.Agent)
	check(t, err)
	var session string
	check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", second.Agent).Scan(&session))
	// Its own had another conversation, as before a /clear.
	_, err = f.db.DB.Exec("UPDATE change_revisions SET session=CASE agent WHEN ? THEN ? ELSE 'before' END", first.Agent, session)
	check(t, err)
	present(second, "three", "c1", 7)
}

// A box's agents present as the host's do. A change is of its box: the same
// number in another box is another change, which nothing from here reaches.
func TestPresentInBox(t *testing.T) {
	f := newPlayers(t)
	f.m.TakeFiles(Attachments{f.db.BlobDir(), t.TempDir(), blob.DefaultLimits()})
	boxed := f.owner(t, f.made, "away")
	const patch = "--- x\n+++ x\n@@ -1 +1 @@\n-old\n+new\n"
	present := func(box string, who StartedAgent, key, change string) msgwire.Answer {
		return f.request(t, box, who, msgwire.Request{Op: "present", Key: key, Title: key, Change: change, Diff: []byte(patch)})
	}
	for _, key := range []string{"one", "two"} {
		if a := present("host", f.boss, key, ""); !a.OK {
			t.Fatal(a)
		}
	}
	if a := present(f.made, boxed, "early", "c1"); a.Error != "not_found" {
		t.Fatal(a)
	}
	if a := present(f.made, boxed, "mine", ""); !a.OK || a.Change != "c1" || a.Revision != 1 {
		t.Fatal(a)
	}
	// What the command prints in the box, which the hub finds in the step's output.
	out := "Presented change c1, revision 1 (1 file, +1 −1). The user can open it under Changes. For a new version, present again with --change c1.\n"
	result := &transcript.ToolResult{Clip: transcript.Clip{Text: out}}
	f.m.mark(viewKey{box: f.made, agent: boxed.Agent}, []conv.Entry{{Events: []transcript.Event{{Result: result}}}}, nil)
	if result.Presented == nil || result.Presented.Title != "mine" {
		t.Fatal(result.Presented)
	}
	if a := present(f.made, boxed, "next", "c1"); !a.OK || a.Revision != 2 {
		t.Fatal(a)
	}
	// The host has c2, the box doesn't.
	if a := present(f.made, boxed, "theirs", "c2"); a.Error != "not_found" {
		t.Fatal(a)
	}
	revisions := func(box string, n int) (got int) {
		t.Helper()
		check(t, f.db.DB.QueryRow("SELECT count(*) FROM change_revisions WHERE box=? AND number=?", box, n).Scan(&got))
		return got
	}
	if revisions("host", 1) != 1 || revisions("host", 2) != 1 || revisions(f.made, 1) != 2 || revisions(f.made, 2) != 0 {
		t.Fatal("a revision went to another box's change")
	}
	comment := transcript.Comment{Path: "x", Line: 1, Lines: []string{"new"}, Text: "Why here?", Change: &transcript.CommentOnChange{ID: "c1", Revision: 2, Marks: "+"}}
	q := Send{Device: "dev_phone", RID: randomRID(), Box: f.made, Agent: boxed.Agent, Run: boxed.Run, Kind: "text", Comments: asJSON([]transcript.Comment{comment})}
	s, err := f.m.Send(t.Context(), q, CommentBytes, 8)
	check(t, err)
	if s.Reason != "" {
		t.Fatal(s)
	}
	f.heard(t, boxed, "Why here?")
	for box, want := range map[string]int{f.made: 1, "host": 0} {
		list, err := ChangeComments(t.Context(), f.db, box, 1, 1+want)
		if want == 0 {
			list, err = ChangeComments(t.Context(), f.db, box, 1, 1)
		}
		check(t, err)
		if len(list) != want {
			t.Fatal(box, list)
		}
	}
	// Revision 2 is the box's alone: the host agent can't be sent a comment on it.
	q.RID, q.Box, q.Agent, q.Run = randomRID(), "host", f.boss.Agent, f.boss.Run
	if s, err := f.m.Send(t.Context(), q, CommentBytes, 8); err == nil || err.Error() != "not_found" {
		t.Fatal(s, err)
	}
}

// A revision counts as at least changes.RevisionFloor, so that tiny ones can't
// grow the database far past the limit.
func TestPresentTinyRevisions(t *testing.T) {
	f := newTalkers(t)
	who := f.owner(t, f.made, "tiny")
	q := msgwire.Request{Op: "present", Key: "k", Title: "t", Diff: []byte("--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\n")}
	if a := f.request(t, f.made, who, q); !a.OK {
		t.Fatal(a)
	}
	// Beside that one, rows for all but one of those that fit.
	_, err := f.db.DB.Exec(`WITH RECURSIVE n(i) AS (VALUES(2) UNION ALL SELECT i+1 FROM n WHERE i<?2)
 INSERT INTO change_revisions(box,number,revision,agent,run,harness,request_key,digest,title,at,files,added,removed,bytes,parser)
 SELECT ?1,1,i,'a','r','codex',cast(i as text),zeroblob(32),'t',1,1,1,0,30,1 FROM n`, f.made, changes.Limit/changes.RevisionFloor-1)
	check(t, err)
	q.Key, q.Change = "last", "c1"
	if a := f.request(t, f.made, who, q); !a.OK {
		t.Fatal(a)
	}
	q.Key = "over"
	if a := f.request(t, f.made, who, q); a.Error != "limit" {
		t.Fatal(a)
	}
	listed, err := changes.Listed(t.Context(), f.db, f.made, who.Agent)
	check(t, err)
	if listed.Used != changes.Limit {
		t.Fatal(listed.Used)
	}
}

func TestPresentedCards(t *testing.T) {
	f := newTalkers(t)
	who := f.owner(t, "host", "presenter")
	line := func(args ...string) string {
		code, out, errs := f.command(t, who, "--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\n", append([]string{"present"}, args...)...)
		if code != 0 {
			t.Fatal(code, out, errs)
		}
		return out
	}
	first := line("--title", "Original")
	second := line("--change", "c1", "--title", "Later")
	card := func(agent, text string) *transcript.Presented {
		result := &transcript.ToolResult{Clip: transcript.Clip{Text: text}}
		f.m.mark(viewKey{box: "host", agent: agent}, []conv.Entry{{Events: []transcript.Event{{Result: result}}}}, nil)
		return result.Presented
	}
	for _, bad := range []string{first + second, strings.Replace(first, "--change c1", "--change c2", 1), strings.Replace(first, "+1", "+2", 1), "", strings.Replace(first, "revision 1", "revision 3", 1)} {
		if a := card(who.Agent, bad); a != nil {
			t.Fatal(bad, a)
		}
	}
	if a := card("another", first); a != nil {
		t.Fatal(a)
	}
	if a := card(who.Agent, "Output:\n"+first); a == nil || a.Deleted || a.Revision != 1 || a.Title != "Original" {
		t.Fatal(a)
	}
	if a := card(who.Agent, strings.Replace(first, "under Changes", "in this conversation", 1)); a == nil || a.Revision != 1 {
		t.Fatal(a)
	}
	if a := card(who.Agent, second); a == nil || a.Revision != 2 || a.Title != "Later" {
		t.Fatal(a)
	}
	var session string
	check(t, f.db.DB.QueryRow("SELECT session FROM box_drivers WHERE agent=?", who.Agent).Scan(&session))
	past, done := f.m.MarkFile(t.Context(), history.File{Key: "claude/" + session})
	defer done()
	got := past([]transcript.Event{{Result: &transcript.ToolResult{Clip: transcript.Clip{Text: first}}}})
	if got[0].Result.Presented == nil {
		t.Fatal(session)
	}
	// A Codex script prints what its command printed: one card for both.
	words := string(asJSON(first))
	// A conversation from before the program was called noclip-api reads the same.
	for _, name := range []string{"noclip-msg", "noclip-api"} {
		cards := 0
		for _, row := range []string{
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"i","command":["sh","-c","git diff | ` + name + ` present"],"status":"completed","exit_code":0,"aggregated_output":` + words + `}}}`,
			`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"s","output":[{"type":"input_text","text":"Script completed"},{"type":"input_text","text":` + words + `}]}}`,
		} {
			v, err := transcript.Decode([]byte(row))
			check(t, err)
			for _, e := range past(codex.Parse(v, transcript.Context{})) {
				if e.Result != nil && e.Result.Presented != nil {
					cards++
				}
			}
		}
		if cards != 1 {
			t.Fatal(name, cards)
		}
	}
	check(t, changes.Delete(t.Context(), f.db, "host", 1))
	if a := string(asJSON(card(who.Agent, first))); a != `{"change":"c1","revision":1,"deleted":true}` {
		t.Fatal(a)
	}
}
