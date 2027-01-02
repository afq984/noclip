package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
	"github.com/afq984/noclip/internal/hub/state"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/coder/websocket"
)

// boxAgent is one with the longest folder, of what takes six bytes each to
// encode (api.md §2.9).
func boxAgent(box string, i int, ended bool) hub.Agent {
	a := hub.Agent{M: "box:" + box, Term: fmt.Sprintf("a-%016x-0123456789abcdef", i), Kind: "claude", HarnessName: "Claude Code",
		Name: strings.Repeat("n", 40), Cwd: strings.Repeat("<", 256), Status: "idle", Box: &hub.BoxRef{Box: box, Agent: fmt.Sprint("a-", i)},
		Driver: &hub.Driver{State: "ready"}}
	if ended {
		a.Driver = &hub.Driver{State: "stopped"}
	}
	return a
}

// listed is a list of every sort of record: agents in boxes,
// ended or not, with questions of 3 KiB and names of every length.
func listed(n int) state.Snapshot {
	s := state.Snapshot{T: "agents.snapshot", Epoch: "e", V: 7}
	for i := range 40 {
		s.Boxes = append(s.Boxes, hub.Box{Box: fmt.Sprintf("b-%016x", i), Label: strings.Repeat("l", 64), Harnesses: []string{"claude"}, Phase: "running"})
	}
	for i := range n {
		var a hub.Agent
		switch i % 4 {
		case 0:
			a = boxAgent(s.Boxes[i%40].Box, i, false)
			a.Questions = []hub.BoxQuestion{{Kind: "ask", Parts: []hub.QuestionPart{{Question: strings.Repeat("q", 3<<10)}}}}
		case 1:
			a = boxAgent(s.Boxes[i%40].Box, i, true)
		case 2:
			a = boxAgent(s.Boxes[i%40].Box, i, false)
			a.Name = strings.Repeat("n", i%97)
		case 3:
			a = boxAgent(s.Boxes[i%40].Box, i, true)
			a.Outcome = "unknown"
		}
		s.Agents = append(s.Agents, a)
	}
	return s
}

func TestPages(t *testing.T) {
	for _, n := range []int{0, 1, 40, 41, 977, 5000} {
		s := listed(n)
		last := func(a hub.Agent) bool { return a.Driver.Ended() && a.Outcome == "" }
		// Those that haven't ended or left a turn unknown, in the order they came, then the rest.
		var want []hub.Agent
		for _, ended := range []bool{false, true} {
			for _, a := range s.Agents {
				if last(a) == ended {
					want = append(want, a)
				}
			}
		}
		out := pages(s)
		var got state.Snapshot
		bytes := 0
		for i, p := range out {
			b, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			bytes += len(b)
			if len(b) > 64<<10 {
				t.Fatal("page", i, "of", n, "agents is", len(b), "bytes")
			}
			if p.Epoch != "e" || p.V != 7 || p.More != (i < len(out)-1) || (p.T == "agents.snapshot") != (i == 0) {
				t.Fatalf("page %d of %d: %s", i, len(out), b[:min(len(b), 200)])
			}
			got.Boxes = append(got.Boxes, p.Boxes...)
			got.Agents = append(got.Agents, p.Agents...)
		}
		if string(raw(got.Boxes)) != string(raw(s.Boxes)) {
			t.Fatal("boxes lost, repeated or out of order")
		}
		if len(got.Agents) != len(want) || len(want) > 0 && string(raw(got.Agents)) != string(raw(want)) {
			t.Fatal("agents lost, repeated or out of order:", len(got.Agents), "of", len(want))
		}
		if most := bytes/(60<<10) + 1; len(out) > most {
			t.Fatal(len(out), "pages for", bytes, "bytes")
		}
	}
	// A record too big for a page has one to itself, and the socket still takes it.
	s := listed(9)
	s.Agents[4].Title = strings.Repeat("t", 80<<10)
	s.Agents[4].Driver = nil
	big := s.Agents[4].Term
	found := 0
	for _, p := range pages(s) {
		if i := slices.IndexFunc(p.Agents, func(a hub.Agent) bool { return a.Term == big }); i >= 0 {
			found++
			if len(p.Agents) != 1 || len(p.Boxes) != 0 || len(raw(p)) > 128<<10 || !newOutbound(nil).push(p, 1) {
				t.Fatal("the big record shares its page, or the socket refuses it", len(p.Agents), len(raw(p)))
			}
		}
	}
	if found != 1 {
		t.Fatal("the big record came", found, "times")
	}
}

// longList gives the hub a list of some 10 MiB, more than the outbound queue and
// the socket's buffers hold between them, and returns the agents' IDs.
func longList(t *testing.T, f *apiFixture) map[string]bool {
	t.Helper()
	want := map[string]bool{}
	f.s.State.Box(hub.Box{Box: "host", Kind: "host", Phase: "running"})
	change(t, f, "idle")
	want[boxAgent("host", 5001, false).Term] = true
	for b := range 2 {
		box := fmt.Sprint("b-", b)
		f.s.State.Box(hub.Box{Box: box, Label: box, Harnesses: []string{}, Phase: "running"})
		agents := []hub.Agent{}
		for i := range 2500 {
			a := boxAgent(box, b*10000+i, i%2 == 0)
			agents, want[a.Term] = append(agents, a), true
		}
		f.s.State.BoxAgents(box, agents)
	}
	return want
}

// app collects a list as the web app does (web/client/session.ts).
type app struct {
	c      *websocket.Conn
	v      int
	agents map[string]bool
	pages  int // of the list being collected
}

// read takes the next message about the list, and says which it was.
func (a *app) read(t *testing.T) string {
	t.Helper()
	for {
		m := read(t, a.c)
		switch typ := get[string](m, "t"); typ {
		case "agents.snapshot", "agents.page":
			if typ == "agents.snapshot" {
				a.v, a.agents, a.pages = get[int](m, "v"), map[string]bool{}, 0
			} else if get[int](m, "v") != a.v {
				t.Fatal("a page of another list")
			}
			a.pages++
			for _, got := range get[[]hub.Agent](m, "agents") {
				if a.agents[got.Term] {
					t.Fatal("twice:", got.Term)
				}
				a.agents[got.Term] = true
			}
			if get[bool](m, "more") {
				return "page"
			}
			return "last"
		case "agents.delta":
			return fmt.Sprint("delta ", get[int](m, "v"))
		}
	}
}

func (a *app) whole(t *testing.T, want map[string]bool) {
	t.Helper()
	for got := a.read(t); got != "last"; got = a.read(t) {
		if got != "page" {
			t.Fatal("between the pages:", got)
		}
	}
	if len(a.agents) != len(want) {
		t.Fatal(len(a.agents), "agents of", len(want))
	}
}

// A list far over the outbound queue's limit arrives whole, and what changes
// while it does follows its last page.
func TestLongListArrives(t *testing.T) {
	f := newAPI(t)
	want := longList(t, f)
	a := &app{c: connect(t, f, websocket.CompressionDisabled)}
	a.c.SetReadLimit(128 << 10)
	send(t, a.c, map[string]any{"t": "resume", "id": "r"})
	if got := a.read(t); got != "page" {
		t.Fatal(got)
	}
	change(t, f, "working")
	time.Sleep(500 * time.Millisecond) // several turns of the publisher
	v := a.v
	a.whole(t, want)
	if got := a.read(t); got != fmt.Sprint("delta ", v+1) {
		t.Fatal("after the last page:", got)
	}
	if a.pages < 100 {
		t.Fatal("the list was to be long:", a.pages, "pages")
	}
}

// A resume while a list arrives drops the pages not yet queued. One that names
// nothing gets the whole list again; one that names where the app still is gets
// what it lacks from there, not from the list it never got.
func TestResumeAmongPages(t *testing.T) {
	f := newAPI(t)
	want := longList(t, f)
	a := &app{c: connect(t, f, websocket.CompressionDisabled)}
	a.c.SetReadLimit(128 << 10)
	before := f.s.State.Catchup("", 0)[0].(state.Snapshot).V
	change(t, f, "working")
	ask := func(id string, agents any) {
		t.Helper()
		m := map[string]any{"t": "resume", "id": id}
		if agents != nil {
			m["agents"] = agents
		}
		send(t, a.c, m)
	}
	ask("1", nil)
	a.read(t)
	ask("2", nil)
	dropped := 0
	for first := a.v; ; {
		if got := a.read(t); got == "last" {
			t.Fatal("the first list was finished")
		}
		if a.pages == 1 { // the second list's snapshot
			if a.v != first {
				t.Fatal("v", a.v, first)
			}
			break
		}
		dropped = a.pages
	}
	a.whole(t, want)
	if dropped >= a.pages-1 {
		t.Fatal("every page of the first list was sent:", dropped, a.pages)
	}

	ask("3", nil)
	a.read(t)
	ask("4", map[string]any{"epoch": f.s.State.Epoch, "v": before})
	for {
		got := a.read(t)
		if got == "page" {
			continue
		}
		if got != fmt.Sprint("delta ", before+1) {
			t.Fatal("after dropping the list:", got)
		}
		break
	}
}

// A change too big for one delta would close the socket, and again at every new
// connection that was owed it. The list goes instead, in pages.
func TestBigChangeSendsTheList(t *testing.T) {
	f := newAPI(t)
	box := hub.Box{Box: "b-0", Harnesses: []string{}, Phase: "running"}
	f.s.State.Box(box)
	agents, want := []hub.Agent{}, map[string]bool{}
	for i := range 500 {
		a := boxAgent("b-0", i, false)
		agents, want[a.Term] = append(agents, a), true
	}
	f.s.State.BoxAgents("b-0", agents)
	open := func(resume map[string]any) *app {
		a := &app{c: connect(t, f, websocket.CompressionDisabled)}
		a.c.SetReadLimit(128 << 10)
		send(t, a.c, resume)
		return a
	}
	a := open(map[string]any{"t": "resume", "id": "r"})
	a.whole(t, want)
	old := a.v

	box.Phase = "stopped"
	f.s.State.Box(box) // lost: every agent goes stale
	a.whole(t, want)
	if a.v != old+1 || a.pages < 2 {
		t.Fatal("v", a.v, "after", old, "in", a.pages, "pages")
	}
	b := open(map[string]any{"t": "resume", "id": "r", "agents": map[string]any{"epoch": f.s.State.Epoch, "v": old}})
	b.whole(t, want)
}

// An app that comes back owed more deltas than the list is long gets the list.
func TestResumeOwedMoreThanTheList(t *testing.T) {
	f := newAPI(t)
	f.s.State.Box(hub.Box{Box: "b-0", Harnesses: []string{}, Phase: "running"})
	agents := []hub.Agent{}
	for i := range 100 {
		agents = append(agents, boxAgent("b-0", i, false))
	}
	f.s.State.BoxAgents("b-0", agents[:30])
	f.s.State.BoxAgents("b-0", agents[:60])
	f.s.State.BoxAgents("b-0", agents[:90])
	f.s.State.BoxAgents("b-0", agents)
	v := f.s.State.Catchup("", 0)[0].(state.Snapshot).V
	for range 120 {
		agents[0].Since++
		f.s.State.BoxAgents("b-0", agents)
	}
	c := connect(t, f, websocket.CompressionDisabled)
	c.SetReadLimit(128 << 10)
	send(t, c, map[string]any{"t": "resume", "id": "r", "agents": map[string]any{"epoch": f.s.State.Epoch, "v": v}})
	if m := read(t, c); get[string](m, "t") != "agents.snapshot" {
		t.Fatal(get[string](m, "t"))
	}
}

// Verify that a running box with 32 active + 32 removed 256-byte bind mounts and
// persisted model lists (including a historical >24 KiB Claude list and AskModels-persisted
// Codex/Agy lists, plus a 4-harness variant) stays below outbound.go's 128 KiB hard frame
// limit through boxes.Manager.AskModels -> boxes.Listed -> state.Registry delta-triggered
// snapshot fallback (Catchup & Resume) -> pages() -> outbound.pushTracked -> live WebSocket.
func TestBoxSnapshotBudgetWithBindMountsAndModels(t *testing.T) {
	dir := t.TempDir()
	db, err := store.OpenWithBoxes(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	home := filepath.Join(dir, "home")
	conf := filepath.Join(dir, "config")
	data := filepath.Join(dir, "data")
	runtime := filepath.Join(dir, "runtime")
	stateDir := filepath.Join(dir, "boxstate")

	// Populate a running 3-harness box with 32 configured and 32 removed normal
	// 256-byte bind mounts on disk.
	if _, err := db.DB.Exec(`
		INSERT INTO boxes(id,label,created_at,home,config_home,data_home,runtime_dir,state_dir,phase,create_device,create_key,create_label,create_harnesses)
			VALUES('b-1','Heavy Box',1,?,?,?,?,?,'creating','dev','k','Heavy Box','["claude","codex","agy"]')`,
		home, conf, data, runtime, stateDir); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec(`
		INSERT INTO box_settings(box,revision,program,harnesses,picks,state_dir,protect)
			VALUES('b-1',1,'p','["claude","codex","agy"]','[]',?,'[]')`, stateDir); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec(`
		UPDATE boxes SET phase='running',desired_revision=1,launch_revision=1 WHERE id='b-1';
		INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at) VALUES('b-1','i-1',1,1,1)`); err != nil {
		t.Fatal(err)
	}

	var configured []launch.Bind
	var reported []launch.BindMount
	for i := range launch.MaxBinds {
		p := fmt.Sprintf("/work/%02d/%s", i, strings.Repeat("a", 246))
		configured = append(configured, launch.Bind{Path: p, Write: true})
		r := fmt.Sprintf("/old/%02d/%s", i, strings.Repeat("b", 247))
		reported = append(reported, launch.BindMount{Bind: launch.Bind{Path: r}, Given: true})
	}
	if err := launch.WriteBindMounts(conf, "b-1", configured); err != nil {
		t.Fatal(err)
	}
	reportPath := launch.BindReportPath(runtime, "b-1")
	if err := os.MkdirAll(filepath.Dir(reportPath), 0o700); err != nil {
		t.Fatal(err)
	}
	reportJSON, err := json.Marshal(launch.BindReport{Invocation: "inv-1", Mounts: reported})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reportPath, reportJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed a historical 120-entry description-free Claude list (~30.8 KiB, asked=0),
	// matching rows copied by ext_0027_harness_lists.sql.
	efforts := []string{"low", "medium", "high", "xhigh"}
	histClaude := make([]adapter.Model, 120)
	for i := range histClaude {
		histClaude[i] = adapter.Model{
			Value:   fmt.Sprintf("hist-model-%03d-%s", i, strings.Repeat("v", 113)),
			Name:    fmt.Sprintf("Hist Model %03d %s", i, strings.Repeat("n", 49)),
			Efforts: efforts,
			Usual:   "high",
		}
	}
	histRaw, err := json.Marshal(histClaude)
	if err != nil {
		t.Fatal(err)
	}
	if len(histRaw) <= 30<<10 {
		t.Fatalf("historical Claude list = %d bytes, expected > 30 KiB", len(histRaw))
	}
	if _, err := db.DB.Exec(`INSERT INTO harness_lists(harness,list,asked) VALUES('claude',?,0)`, string(histRaw)); err != nil {
		t.Fatal(err)
	}

	// Persist Codex within the 24 KiB maxOffered cap (matching saveOffered output;
	// boxes/modellists_test.go also covers direct saveOffered/addOffered persistence),
	// and persist Agy (100 models) through real boxes.Manager.AskModels -> saveOffered ->
	// modelsChanged -> changed -> fitBoxModels -> OnChange.
	const maxPersisted = 24 << 10
	codexModels := make([]adapter.Model, 100)
	for i := range codexModels {
		desc := strings.Repeat("d", 256)
		if i >= 40 {
			desc = "" // tail-first description shedding within maxOffered
		}
		codexModels[i] = adapter.Model{
			Value:       fmt.Sprintf("x-%03d-%s", i, strings.Repeat("x", 20)),
			Name:        fmt.Sprintf("X %03d %s", i, strings.Repeat("N", 20)),
			Description: desc,
			Efforts:     efforts,
			Usual:       "high",
		}
	}
	codexRaw, err := json.Marshal(codexModels)
	if err != nil {
		t.Fatal(err)
	}
	if len(codexRaw) > maxPersisted {
		t.Fatalf("codex fixture = %d bytes, exceeds maxOffered %d", len(codexRaw), maxPersisted)
	}
	if _, err := db.DB.Exec(`INSERT INTO harness_lists(harness,list,asked) VALUES('codex',?,1)`, string(codexRaw)); err != nil {
		t.Fatal(err)
	}

	askHome := filepath.Join(dir, "ask-home")
	fakeDir := filepath.Join(dir, "fake-harnesses")
	if err := os.MkdirAll(fakeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	type agyEntry struct {
		ModelID string `json:"modelId"`
		Name    string `json:"name"`
	}
	agyModels := make([]agyEntry, 100)
	for i := range agyModels {
		agyModels[i] = agyEntry{
			ModelID: fmt.Sprintf("a-%03d-%s", i, strings.Repeat("x", 96)),
			Name:    fmt.Sprintf("A %03d %s", i, strings.Repeat("N", 56)),
		}
	}
	agyResult, err := json.Marshal(map[string]any{
		"sessionId": "11111111-1111-4111-8111-111111111111",
		"models":    map[string]any{"availableModels": agyModels},
	})
	if err != nil {
		t.Fatal(err)
	}
	agySuffixPath := filepath.Join(fakeDir, "agy-new.json")
	if err := os.WriteFile(agySuffixPath, append([]byte(`,"result":`), append(agyResult, '}')...), 0o600); err != nil {
		t.Fatal(err)
	}
	agyBin := filepath.Join(askHome, ".local/bin/agy")
	if err := os.MkdirAll(filepath.Dir(agyBin), 0o700); err != nil {
		t.Fatal(err)
	}
	agyScript := fmt.Sprintf(`#!/bin/sh
while IFS= read -r line; do
  id=${line#*\"id\":\"}
  id=${id%%%%\"*}
  case "$line" in
    *'"method":"initialize"'*) printf '{"jsonrpc":"2.0","id":"%%s","result":{"protocolVersion":1,"agentCapabilities":{}}}\n' "$id" ;;
    *'"method":"session/new"'*) printf '{"jsonrpc":"2.0","id":"%%s"' "$id"; cat '%s'; printf '\n' ;;
  esac
done
`, agySuffixPath)
	if err := os.WriteFile(agyBin, []byte(agyScript), 0o700); err != nil {
		t.Fatal(err)
	}
	agyLogin := filepath.Join(askHome, ".gemini/antigravity-cli/antigravity-oauth-token-unified")
	if err := os.MkdirAll(filepath.Dir(agyLogin), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agyLogin, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgrRuntime := filepath.Join(dir, "mgr-runtime")
	if err := os.MkdirAll(mgrRuntime, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr, err := boxes.LockRuntime(mgrRuntime)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	if err := mgr.Attach(db); err != nil {
		t.Fatal(err)
	}
	var changedBoxes []hub.Box
	mgr.OnChange(func(b hub.Box) { changedBoxes = append(changedBoxes, b) })
	if err := mgr.AskModels(askHome, "agy"); err != nil {
		t.Fatalf("AskModels(agy): %v", err)
	}
	if len(changedBoxes) == 0 {
		t.Fatal("AskModels(agy) did not trigger OnChange")
	}
	if changedRaw, err := json.Marshal(changedBoxes[len(changedBoxes)-1]); err != nil || len(changedRaw) > 120<<10 {
		t.Fatalf("OnChange box = %d bytes (err=%v), exceeds 120 KiB target", len(changedRaw), err)
	}

	// Verify DB row sizes: historical Claude (>24 KiB) intact; Codex & Agy persisted <= 24 KiB.
	for _, h := range []string{"codex", "agy"} {
		var raw string
		var asked bool
		if err := db.DB.QueryRow(`SELECT list,asked FROM harness_lists WHERE harness=?`, h).Scan(&raw, &asked); err != nil {
			t.Fatalf("read %s harness_lists: %v", h, err)
		}
		if !asked || len(raw) > maxPersisted || len(raw) == 0 {
			t.Fatalf("%s persisted list: asked=%v len=%d (want true, 1..%d)", h, asked, len(raw), maxPersisted)
		}
	}

	gotBoxes, err := boxes.Listed(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotBoxes) != 1 {
		t.Fatalf("got %d boxes, want 1", len(gotBoxes))
	}
	box3 := gotBoxes[0]
	if len(box3.BindMounts) != 2*launch.MaxBinds {
		t.Fatalf("got %d bind mounts, want %d", len(box3.BindMounts), 2*launch.MaxBinds)
	}
	if !reflect.DeepEqual(box3.Models, box3.ModelsOf["claude"]) {
		t.Fatal("box3.Models diverged from box3.ModelsOf[\"claude\"]")
	}
	for _, h := range []string{"claude", "codex", "agy"} {
		if len(box3.ModelsOf[h]) == 0 {
			t.Fatalf("box3 emptied harness %q", h)
		}
	}
	box3Raw, err := json.Marshal(box3)
	if err != nil {
		t.Fatal(err)
	}
	if len(box3Raw) > 120<<10 {
		t.Fatalf("Listed 3-harness box = %d bytes, exceeds 120 KiB target", len(box3Raw))
	}

	// Build a 4-harness box near the 120 KiB fitted ceiling (4 harnesses + legacy Models
	// + 64 normal 256-byte bind mounts) to verify 4-harness delta-triggered fallback too.
	box4 := box3
	box4.Harnesses = []string{"claude", "codex", "agy", "extra"}
	box4.ModelsOf = map[string][]hub.ModelChoice{
		"claude": slices.Clone(box3.ModelsOf["claude"][:min(40, len(box3.ModelsOf["claude"]))]),
		"codex":  slices.Clone(box3.ModelsOf["codex"][:min(70, len(box3.ModelsOf["codex"]))]),
		"agy":    slices.Clone(box3.ModelsOf["agy"][:min(70, len(box3.ModelsOf["agy"]))]),
		"extra":  boxes.Choices(histClaude[:60]),
	}
	box4.Models = box4.ModelsOf["claude"]
	box4Raw, err := json.Marshal(box4)
	if err != nil {
		t.Fatal(err)
	}
	if len(box4Raw) <= 64<<10 || len(box4Raw) > 120<<10 {
		t.Fatalf("4-harness box = %d bytes, expected in (64 KiB, 120 KiB]", len(box4Raw))
	}

	verifyDelivery := func(t *testing.T, box hub.Box) {
		t.Helper()
		f := newAPI(t)

		// Publish an initial lightweight box first and connect a live client at prevV.
		initial := hub.Box{Box: box.Box, Label: box.Label, Phase: "running", Harnesses: box.Harnesses}
		f.s.State.Box(initial)
		cLive := connect(t, f, websocket.CompressionDisabled)
		cLive.SetReadLimit(128 << 10)
		send(t, cLive, map[string]any{"t": "resume", "id": "r-init"})
		initMsg := read(t, cLive)
		if get[string](initMsg, "t") != "agents.snapshot" {
			t.Fatalf("initial resume got %v, want agents.snapshot", initMsg["t"])
		}
		prevV := int64(get[int](initMsg, "v"))

		// Publish the heavy box: delta exceeds 64 KiB maxDelta, triggering snapshot fallback.
		f.s.State.Box(box)

		catchup := f.s.State.Catchup(f.s.State.Epoch, prevV)
		if len(catchup) != 1 {
			t.Fatalf("Catchup returned %d messages, want 1 snapshot fallback", len(catchup))
		}
		snap, ok := catchup[0].(state.Snapshot)
		if !ok {
			t.Fatalf("Catchup returned %T, want state.Snapshot fallback for oversized box delta", catchup[0])
		}
		resumed := f.s.State.Resume(f.s.State.Epoch, prevV)
		if len(resumed) != 1 {
			t.Fatalf("Resume returned %d messages, want 1 snapshot fallback", len(resumed))
		}
		if _, ok := resumed[0].(state.Snapshot); !ok {
			t.Fatalf("Resume returned %T, want state.Snapshot fallback for oversized box delta", resumed[0])
		}

		// Verify pages() + outbound.pushTracked accept every page well under 128 KiB.
		out := newOutbound(nil)
		for i, page := range pages(snap) {
			rawPage, err := json.Marshal(page)
			if err != nil {
				t.Fatal(err)
			}
			if len(rawPage) > 128<<10 {
				t.Fatalf("snapshot page %d is %d bytes, exceeds 128 KiB hard limit", i, len(rawPage))
			}
			if !out.pushTracked(page, 1, nil) {
				t.Fatalf("outbound rejected snapshot page %d (%d bytes) with 4408", i, len(rawPage))
			}
		}

		// Active live client receives the delta-triggered snapshot fallback with zero 4408.
		liveFallback := read(t, cLive)
		if get[string](liveFallback, "t") != "agents.snapshot" {
			t.Fatalf("live client got %v, want agents.snapshot fallback", liveFallback["t"])
		}
		liveRaw, err := json.Marshal(liveFallback)
		if err != nil {
			t.Fatal(err)
		}
		if len(liveRaw) > 128<<10 {
			t.Fatalf("live fallback frame = %d bytes, exceeds 128 KiB", len(liveRaw))
		}

		// Reconnecting client resuming from prevV also receives the snapshot fallback with zero 4408.
		cReconnect := connect(t, f, websocket.CompressionDisabled)
		cReconnect.SetReadLimit(128 << 10)
		send(t, cReconnect, map[string]any{"t": "resume", "id": "r-reconnect", "agents": map[string]any{"epoch": f.s.State.Epoch, "v": prevV}})
		reconnectMsg := read(t, cReconnect)
		if get[string](reconnectMsg, "t") != "agents.snapshot" {
			t.Fatalf("reconnecting resume got %v, want agents.snapshot fallback", reconnectMsg["t"])
		}

		// Fresh client without cursor receives agents.snapshot with zero 4408.
		cFresh := connect(t, f, websocket.CompressionDisabled)
		cFresh.SetReadLimit(128 << 10)
		send(t, cFresh, map[string]any{"t": "resume", "id": "r-fresh"})
		freshMsg := read(t, cFresh)
		if get[string](freshMsg, "t") != "agents.snapshot" {
			t.Fatalf("fresh resume got %v, want agents.snapshot", freshMsg["t"])
		}
		t.Logf("live WS delta-triggered snapshot fallback frame: %d bytes (limit=%d, harnesses=%d)",
			len(liveRaw), 128<<10, len(box.ModelsOf))
	}

	t.Run("3-harness persisted AskModels + historical Claude + delta fallback", func(t *testing.T) {
		verifyDelivery(t, box3)
	})
	t.Run("4-harness + 64 bind mounts + delta fallback", func(t *testing.T) {
		verifyDelivery(t, box4)
	})
}
