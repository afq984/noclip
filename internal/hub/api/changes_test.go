package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/hub/blob"
	"github.com/afq984/noclip/internal/hub/changes"
)

func TestReviewChanges(t *testing.T) {
	f := newAPI(t)
	db := f.s.Store
	check(t, db.InstallBoxes())
	limits := blob.DefaultLimits()
	f.s.Boxes = &Boxes{Attach: &limits}
	run := func(sql string, args ...any) { t.Helper(); _, err := db.DB.Exec(sql, args...); check(t, err) }
	run(`INSERT INTO boxes(id,label,created_at,phase,home,config_home,data_home,runtime_dir,state_dir,
 create_device,create_key,create_label,create_harnesses) VALUES('host','saved',1,'creating','/home','/config','/data','/run','/state','dev','host','saved','[]');
 INSERT INTO presented_changes(box,number) VALUES('host',1),('host',2)`)
	const patch = "--- a\n+++ b\n@@ -1 +1 @@\n-x\n+y\n"
	run(`INSERT INTO change_revisions(box,number,revision,agent,run,harness,request_key,digest,title,at,files,added,removed,bytes,parser)
 VALUES('host',1,1,'a','r','codex','k',zeroblob(32),'first',5,1,1,1,?1,1),
 ('host',2,1,'b','r','codex','m',zeroblob(32),'other',5,1,1,1,?1,1),
 ('host',1,2,'b','r','codex','l',zeroblob(32),'second',5,1,1,1,?1,1)`, len(patch))
	run("INSERT INTO change_diffs SELECT accepted,? FROM change_revisions", []byte(patch))
	c, welcome := connectWelcome(t, f)
	if strings.Contains(string(welcome["boxes"]), "changes") {
		t.Fatal("enabled by default")
	}
	ask := func(id, op string, rev int) map[string]json.RawMessage {
		send(t, c, map[string]any{"t": "change." + op, "id": id, "box": "host", "agent": "a", "change": "c1", "revision": rev})
		return read(t, c)
	}
	if m := ask("off", "delete", 1); get[string](m, "code") != "not_supported" {
		t.Fatal(string(raw(m)))
	}
	changes.Host.Store(true)
	t.Cleanup(func() { changes.Host.Store(false) })
	c, welcome = connectWelcome(t, f)
	c.SetReadLimit(64 << 10)
	if !strings.Contains(string(welcome["boxes"]), `"changes":true`) {
		t.Fatal(string(welcome["boxes"]))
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
	if l := list("l"); len(l.Changes) != 1 || l.Used != 3*int64(len(patch)) || l.Limit != changes.Limit || l.Changes[0].Bytes != 2*int64(len(patch)) || l.Changes[0].Revisions[0].Title != "second" {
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
	fetch(content, 200, `"title":"first"`)
	fetch(comments, 200, "[]")
	fetch(strings.Replace(content, "part=content", "part=comments", 1), 403, "")
	fetch(strings.Replace(content, "revision=1", "revision=2", 1), 403, "")
	run("DELETE FROM change_diffs WHERE accepted=1")
	fetch(content, 422, "")
	if m := ask("d", "delete", 0); get[string](m, "t") != "ok" {
		t.Fatal(string(raw(m)))
	}
	fetch(content, 404, "")
	fetch(comments, 404, "")
	if l := list("empty"); len(l.Changes) != 0 || l.Used != int64(len(patch)) {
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
