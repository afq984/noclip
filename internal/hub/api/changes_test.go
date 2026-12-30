package api

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/changes"
	"github.com/afq984/noclip/internal/hub/hubtest"
)

func TestReviewChanges(t *testing.T) {
	f := newAPI(t)
	db := f.s.Store
	check(t, db.InstallBoxes())
	limits := blob.DefaultLimits()
	f.s.Boxes = &Boxes{Attach: &limits}
	run := func(sql string, args ...any) { t.Helper(); _, err := db.DB.Exec(sql, args...); check(t, err) }
	hostAgent(run, t.TempDir(), sessionID(1))
	run(`INSERT INTO presented_changes(box,number) VALUES('host',1),('host',2)`)
	const patch = "--- a\n+++ b\n@@ -1 +1 @@\n-x\n+y\n"
	run(`INSERT INTO change_revisions(box,number,revision,agent,run,harness,request_key,digest,title,at,files,added,removed,bytes,parser)
 VALUES('host',1,1,'a','r','codex','k',zeroblob(32),'first',5,1,1,1,?1,1),
 ('host',2,1,'b','r','codex','m',zeroblob(32),'other',5,1,1,1,?1,1),
 ('host',1,2,'b','r','codex','l',zeroblob(32),'second',5,1,1,1,?1,1)`, len(patch))
	run("INSERT INTO change_diffs SELECT accepted,? FROM change_revisions", []byte(patch))
	c, welcome := connectWelcome(t, f)
	ask := func(id, op string, rev int) map[string]json.RawMessage {
		send(t, c, map[string]any{"t": "change." + op, "id": id, "box": "host", "agent": "a", "change": "c1", "revision": rev})
		return read(t, c)
	}
	c.SetReadLimit(64 << 10)
	if !strings.Contains(string(welcome["boxes"]), `"boxChanges":true`) || !strings.Contains(string(welcome["boxes"]), `"changes":true`) {
		t.Fatal(string(welcome["boxes"]))
	}
	send(t, c, map[string]any{"t": "change.list", "id": "boxed", "box": "b-one", "agent": "a"})
	if m := read(t, c); get[string](m, "t") != "change.listed" || !strings.Contains(string(raw(m)), `"changes":[]`) {
		t.Fatal(string(raw(m)))
	}
	list := func(id string) changes.List {
		m := ask(id, "list", 0)
		if get[string](m, "t") != "change.listed" {
			t.Fatal(string(raw(m)))
		}
		var l changes.List
		check(t, json.Unmarshal(raw(m), &l))
		return l
	}
	if l := list("l"); len(l.Changes) != 1 || l.Used != 3*changes.RevisionFloor || l.Limit != changes.Limit || l.Changes[0].Bytes != 2*int64(len(patch)) || l.Changes[0].Revisions[0].Title != "second" ||
		l.Changes[0].Revisions[0].Agent != "b" || l.Changes[0].Revisions[1].Agent != "a" {
		t.Fatal(l)
	}
	if m := ask("bad", "open", 3); get[string](m, "code") != "not_found" {
		t.Fatal(string(raw(m)))
	}
	m := ask("o", "open", 1)
	if get[int](m, "latest") != 2 {
		t.Fatal(string(raw(m)))
	}
	content, comments := get[string](m, "content"), get[string](m, "comments")
	fetch := func(url string, status int, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, httptest.NewRequest("GET", "https://hub.test"+url, nil))
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), want) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	fetch(content, 200, `"title":"first","at":5,"agent":"a"`)
	fetch(comments, 200, "[]")
	// A second read on the same ticket sees a new quote, but not
	// the other change or a message the user later cancelled.
	run(`INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,state,body_sha)
 VALUES('host',1,'device','k1','j-1','message','held',zeroblob(32))`)
	run(`INSERT INTO box_sends(device_id,rid,req_sha,box,agent,kind,hub_id,accepted_at,at,version)
 VALUES('device',?,zeroblob(32),'host','a-1','message',1,7,8,1)`, boxRID(1))
	run(`INSERT INTO send_comments VALUES('host','device','k1',zeroblob(32),'',
 '[{"path":"b","line":1,"lines":["x"],"text":"why","change":{"id":"c1","revision":1,"marks":"-","old":true}},
 {"path":"c","line":1,"lines":["z"],"text":"other","change":{"id":"c2","revision":1,"marks":"+"}}]')`)
	fetch(comments, 200, `"old":true`)
	run("UPDATE box_requests SET state='discarded' WHERE hub_id=1")
	run("UPDATE box_sends SET reason='cancelled' WHERE hub_id=1")
	fetch(comments, 200, "[]")
	expired, err := url.Parse(content)
	check(t, err)
	query := expired.Query()
	query.Del("t")
	query.Set("t", f.s.blobToken("change", query.Encode(), f.device.ID, time.Now().Add(-time.Minute), ""))
	expired.RawQuery = query.Encode()
	fetch(expired.String(), 403, "")
	fetch(strings.Replace(content, "part=content", "part=comments", 1), 403, "")
	fetch(strings.Replace(content, "revision=1", "revision=2", 1), 403, "")
	run("DELETE FROM change_diffs WHERE accepted=1")
	fetch(content, 422, "")
	tablet := *f
	tablet.device, tablet.key = hubtest.Pair(t, f.s.Auth, "Tablet")
	other, _ := connectWelcome(t, &tablet)
	tab, _ := connectWelcome(t, f)
	if m := ask("d", "delete", 0); get[string](m, "t") != "ok" {
		t.Fatal(string(raw(m)))
	}
	for _, notice := range []map[string]json.RawMessage{read(t, other), read(t, tab)} {
		if len(notice) != 3 || get[string](notice, "t") != "change.deleted" || get[string](notice, "box") != "host" || get[string](notice, "change") != "c1" {
			t.Fatal(string(raw(notice)))
		}
	}
	fetch(content, 404, "")
	fetch(comments, 404, "")
	if l := list("empty"); len(l.Changes) != 0 || l.Used != changes.RevisionFloor {
		t.Fatal(l)
	}
	if m := ask("gone", "open", 1); get[string](m, "code") != "not_found" {
		t.Fatal(string(raw(m)))
	}
	// A long history still has a row and can be deleted. The total size
	// includes every diff, including those without a title in this reply.
	run(`INSERT INTO presented_changes(box,number) VALUES('host',3),('host',4);
 WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<301)
 INSERT INTO change_revisions(box,number,revision,agent,run,harness,request_key,digest,title,at,files,added,removed,bytes,parser)
 SELECT 'host',CASE i WHEN 1 THEN 3 ELSE 4 END,max(1,i-1),'a','r','codex',cast(i as text),zeroblob(32),?,5,1,1,1,10,1 FROM n`, strings.Repeat("x", 200))
	l := list("long")
	if len(l.Changes) != 1 || l.More != 1 || l.Changes[0].Bytes != 3000 || len(l.Changes[0].Revisions) >= 300 || l.Changes[0].Revisions[0].Revision != 300 {
		t.Fatalf("long history: %d changes and %d more", len(l.Changes), l.More)
	}
}
