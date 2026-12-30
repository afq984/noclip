package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/agy/agytest"
	"github.com/afq984/noclip/internal/hub/history"
	"github.com/afq984/noclip/internal/transcript"
	"github.com/afq984/noclip/internal/transcript/conv"
)

// Antigravity's conversations of this computer are in History as Claude Code's and Codex's are, and
// those of its host agents under the agent.
func TestHistoryOfAntigravity(t *testing.T) {
	f := newAPI(t)
	home := t.TempDir()
	computer := history.New(home)
	f.s.Local, f.s.Files, f.s.Boxes = computer, computer, &Boxes{}
	check(t, f.s.Store.InstallBoxes())
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := f.s.Store.DB.Exec(q, args...)
		check(t, err)
	}
	exec(`DELETE FROM sightings`)
	hostAgent(exec, home, sessionID(9))
	onDisk(t, home, 4, 1)
	for n, minute := range map[int]int{1: 3, 2: 2, 3: 0} {
		file := agytest.New(t, home, sessionID(n), home+"/web")
		if n != 3 {
			file.Asks(fmt.Sprint("Job ", n))
		}
		file.Says("I start.", true)
		file.Close()
		at := time.UnixMilli(int64(minute) * 60000)
		check(t, os.Chtimes(filepath.Join(home, agy.Folder, sessionID(n)+".db"), at, at))
	}
	exec(`INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,session,outcome)
		VALUES('host','i',2,'j-2','agent','device','k-2','a-2','agy',1,?,'notStarted')`, sessionID(2))
	exec(`INSERT INTO agent_starts(box,job,operation,folder,mode,model,starter,stock_version) VALUES('host','j-2','create',?,'m','m','owner',1)`, home+"/src")
	exec(`INSERT INTO box_drivers(box,agent,job,harness,name,session,disposition) VALUES('host','a-2','j-2','agy','Second',?,'ended')`, sessionID(2))
	c, _ := connectWelcome(t, f)
	asked := 0
	rows := func(q map[string]any) (out []string) {
		t.Helper()
		asked++
		q["t"], q["id"] = "history.query", fmt.Sprint("h", asked)
		send(t, c, q)
		for _, r := range get[[]historyRow](until(t, c, "history.page"), "rows") {
			if r.Kind == "agy" {
				out = append(out, fmt.Sprintf("%s %s %s %s %s at=%d", r.M, r.Key, r.Term, cmpTitle(r), r.Cwd, r.LastSeenAt/60000))
				if r.Live || !r.Open || r.Continue != nil {
					t.Errorf("%+v", r)
				}
			}
		}
		return out
	}
	want := []string{
		"local agy/" + sessionID(1) + "  Job 1 ~/web at=3",
		"box:host agy/" + sessionID(2) + " a-2 Second ~/src at=2",
	}
	for _, up := range []bool{true, false} {
		f.fake.Up = up
		if got := rows(map[string]any{}); !slices.Equal(got, want) {
			t.Errorf("linked %v: %q", up, got)
		}
	}
	for q, want := range map[string][]string{"job 1": want[:1], home + "/web": want[:1], "second": want[1:], "i start": nil} {
		if got := rows(map[string]any{"q": q}); !slices.Equal(got, want) {
			t.Errorf("%s: %q", q, got)
		}
	}
}

// Such a conversation is read as a box agent's is, but it's this computer's.
func TestStepsConversation(t *testing.T) {
	f := newAPI(t)
	home := t.TempDir()
	computer := history.New(home)
	file := agytest.New(t, home, sessionID(1), "")
	long := strings.Repeat("A long answer. ", 3000)
	for n := range 40 {
		file.Asks(fmt.Sprint("Job ", n))
		file.Says(long, true)
	}
	check(t, os.WriteFile(filepath.Join(home, agy.Folder, sessionID(3)+".db"), []byte("something else"), 0o600))
	c, _ := connectWelcome(t, f)
	c.SetReadLimit(1 << 20)
	key := "agy/" + sessionID(1)
	asks := func(typ, id, key string, more map[string]any) {
		t.Helper()
		q := map[string]any{"t": typ, "id": id, "m": "local", "key": key}
		for k, v := range more {
			q[k] = v
		}
		send(t, c, q)
	}
	refused := func(typ, id, key string, more map[string]any, want string) {
		t.Helper()
		asks(typ, id, key, more)
		if got := until(t, c, "err"); get[string](got, "code") != want || get[string](got, "re") != id {
			t.Errorf("%s of %s: %s for %s, want %s", typ, key, got["code"], got["re"], want)
		}
	}
	refused("conv.open", "a", key, nil, "machine_unreachable")
	f.s.Local, f.s.Files = computer, computer
	refused("conv.open", "b", "agy/"+sessionID(2), nil, "not_found")
	refused("conv.open", "c", "agy/"+sessionID(3), nil, "coordinator")
	refused("conv.before", "d", key, map[string]any{"before": "x"}, "not_found")
	refused("conv.more", "e", key, nil, "not_supported")

	type frame struct {
		T, Re, M, Key, Start string
		FromStart            bool
		Events               []struct {
			Kind, Text string
			From       *transcript.From
			More       *transcript.More
		}
		Liveness conv.Liveness
		Reset    *conv.Reset
	}
	next := func() (p frame) {
		t.Helper()
		check(t, json.Unmarshal(raw(read(t, c)), &p))
		return p
	}
	page := func(id string) frame {
		t.Helper()
		p := next()
		if p.T != "conv.page" || p.Re != id || p.M != "local" || p.Key != key || p.Liveness.State != "none" || p.Liveness.Reason != "unwatched" {
			t.Fatalf("%s %s %s %s %+v", p.T, p.Re, p.M, p.Key, p.Liveness)
		}
		return p
	}
	asks("conv.open", "f", key, nil)
	first := page("f")
	last := first.Events[len(first.Events)-1]
	if first.Reset == nil || first.FromStart || last.More == nil {
		t.Fatalf("%+v", first)
	}
	asks("conv.fetch", "g", key, map[string]any{"handle": last.More.Handle, "offset": 0})
	if got := until(t, c, "conv.text"); !strings.HasPrefix(long, get[string](got, "text")) || len(get[string](got, "text")) < 1000 || get[string](got, "m") != "local" {
		t.Errorf("%.200s", got)
	}
	n := 0
	for at := first; !at.FromStart && n < 100; n++ {
		id := fmt.Sprint("p", n)
		asks("conv.before", id, key, map[string]any{"before": at.Start})
		if at = page(id); at.FromStart && at.Events[0].Text != "Job 0" {
			t.Errorf("starts with %+v", at.Events[0])
		}
	}
	if n == 0 || n == 100 {
		t.Error("pages:", n)
	}
	file.Asks("One more")
	if p := next(); p.T != "conv.events" || len(p.Events) != 1 || p.Events[0].Kind != "user" || p.Events[0].Text != "One more" || p.Events[0].From != nil {
		t.Errorf("%+v", p)
	}
	send(t, c, map[string]any{"t": "conv.close", "m": "local", "key": key})
	refused("conv.before", "z", key, map[string]any{"before": first.Start}, "not_found")
}
