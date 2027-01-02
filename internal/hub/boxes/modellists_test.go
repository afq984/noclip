package boxes

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/client"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// What an agent tells only adds to a harness's list, and nothing once the harness's server told it.
// Only what the server told takes a model out.
func TestOfferedModels(t *testing.T) {
	f := newFixture(t)
	_, k := f.claudeAgent(t)
	told := func(payload string) {
		t.Helper()
		check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error { return addOffered(t.Context(), c, k, []byte(payload)) }))
	}
	asked := func(server bool, models ...adapter.Model) {
		t.Helper()
		check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error { return saveOffered(t.Context(), c, "claude", models, server) }))
	}
	is := func(what, want string) {
		t.Helper()
		list, err := records{f.db}.offered(t.Context(), "claude")
		check(t, err)
		var all []string
		for _, m := range list {
			all = append(all, m.Value+":"+m.Name)
		}
		if got := strings.Join(all, " "); got != want {
			t.Errorf("%s: offers %q, want %q", what, got, want)
		}
	}
	told(`{"models":[{"value":"big","name":"Big 1"}]}`)
	told(`{"models":[{"value":"big","name":"Another"},{"value":"old","name":"Old"}]}`)
	told(`{"models":[]}`)
	told(`{"models":{}}`)
	is("told by agents", "big:Big 1 old:Old")
	big, small, late := adapter.Model{Value: "big", Name: "Big 2"}, adapter.Model{Value: "small", Name: "Small"}, adapter.Model{Value: "late", Name: "Late"}
	asked(false, small, big)
	is("a built-in answer", "small:Small big:Big 2 old:Old")
	told(`{"models":[{"value":"added","name":"Added"}]}`)
	is("told after it", "small:Small big:Big 2 old:Old added:Added")
	asked(true, big, late)
	is("the server's", "big:Big 2 late:Late")
	told(`{"models":[{"value":"old","name":"Old"}]}`)
	is("told after the server", "big:Big 2 late:Late")
	asked(false, small)
	is("then a built-in one", "small:Small big:Big 2 late:Late")
	f.exec(t, "UPDATE harness_lists SET list='[{',asked=0")
	is("a damaged list", "")
	told(`{"models":[{"value":"big","name":"Big 1"}]}`)
	is("told after that", "big:Big 1")
}

func TestJoinedModels(t *testing.T) {
	many := func(from int) (all []adapter.Model) {
		for i := range 200 {
			all = append(all, adapter.Model{Value: fmt.Sprint("m", from+i), Name: strings.Repeat("x", 64)})
		}
		return all
	}
	all := joined(many(0), many(100))
	if b, err := json.Marshal(all); err != nil || len(b) > maxOffered || len(b) < maxOffered-100 || all[200].Value != "m200" {
		t.Errorf("%d models take %d bytes, and the first one added is %s (%v)", len(all), len(b), all[200].Value, err)
	}
}

func syntheticModels(n, descLen int) []adapter.Model {
	efforts := []string{"low", "medium", "high", "xhigh"}
	desc := strings.Repeat("d", descLen)
	out := make([]adapter.Model, n)
	for i := range n {
		out[i] = adapter.Model{
			Value:       fmt.Sprintf("provider-model-%02d-thinking", i+1),
			Name:        fmt.Sprintf("Provider Model %02d Thinking", i+1),
			Description: desc,
			Efforts:     efforts,
			Usual:       "high",
		}
	}
	return out
}

// Verify 60 realistic models fit cleanly within the 24 KiB harness_lists budget
// (shedding descriptions before dropping models when descriptions push past 24 KiB)
// and that a 4-harness hub.Box snapshot stays inside client frame budgets.
func TestSixtyModelBudget(t *testing.T) {
	f := newFixture(t)
	roundTrip := func(harness string, in []adapter.Model) ([]adapter.Model, int) {
		t.Helper()
		check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
			return saveOffered(t.Context(), c, harness, in, true)
		}))
		var raw string
		check(t, f.db.DB.QueryRow("SELECT list FROM harness_lists WHERE harness=?", harness).Scan(&raw))
		if len(raw) > maxOffered {
			t.Fatalf("%s saved list is %d bytes, exceeds maxOffered %d", harness, len(raw), maxOffered)
		}
		got, asked, err := readOffered(t.Context(), f.db.DB, harness)
		check(t, err)
		if !asked {
			t.Fatalf("%s asked = false, want true", harness)
		}
		return got, len(raw)
	}

	// 1. 60 ACP-shaped models (labels + 4 efforts + usual, no descriptions).
	compactIn := syntheticModels(60, 0)
	compactGot, compactBytes := roundTrip("compact60", compactIn)
	if len(compactGot) != 60 {
		t.Fatalf("compact 60 models: saved %d, want 60", len(compactGot))
	}
	for i, m := range compactGot {
		if m.Value != compactIn[i].Value || m.Name != compactIn[i].Name || len(m.Efforts) != 4 || m.Usual != "high" {
			t.Fatalf("compact model %d changed: %+v", i, m)
		}
	}

	// 2. 60 realistic models with 80-byte descriptions: all 60 models and descriptions fit within 24 KiB.
	moderateIn := syntheticModels(60, 80)
	moderateGot, moderateBytes := roundTrip("moderate60", moderateIn)
	if len(moderateGot) != 60 || moderateGot[59].Description != moderateIn[59].Description {
		t.Fatalf("moderate 60 models: saved %d (last desc len %d), want all 60 with descriptions",
			len(moderateGot), len(moderateGot[len(moderateGot)-1].Description))
	}

	// 3. 60 heavy models with max 256-byte descriptions, resolved IDs, and 5 efforts (> 24 KiB raw):
	// descriptions are shed from the end so all 60 models remain selectable within maxOffered.
	heavyIn := syntheticModels(60, 256)
	for i := range heavyIn {
		heavyIn[i].Resolved = fmt.Sprintf("provider-model-%02d-thinking-20270101", i+1)
		heavyIn[i].Efforts = []string{"low", "medium", "high", "xhigh", "max"}
	}
	rawHeavy, err := json.Marshal(heavyIn)
	check(t, err)
	if len(rawHeavy) <= maxOffered {
		t.Fatalf("heavy 60-model input is only %d bytes, expected > %d to exercise shedding", len(rawHeavy), maxOffered)
	}
	heavyGot, heavyBytes := roundTrip("heavy60", heavyIn)
	if len(heavyGot) != 60 {
		t.Fatalf("heavy 60 models: saved %d, want all 60 preserved after description shedding", len(heavyGot))
	}
	if heavyGot[0].Description == "" || heavyGot[59].Description != "" {
		t.Errorf("expected tail-first description shedding: first desc len=%d, last desc len=%d",
			len(heavyGot[0].Description), len(heavyGot[59].Description))
	}
	for i, m := range heavyGot {
		if m.Value != heavyIn[i].Value || m.Resolved != heavyIn[i].Resolved || m.Name != heavyIn[i].Name || len(m.Efforts) != 5 || m.Usual != "high" {
			t.Fatalf("heavy model %d lost non-description fields: %+v", i, m)
		}
	}
	if heavyIn[59].Description == "" {
		t.Fatal("saveOffered mutated caller's input slice")
	}

	// 4. Client snapshot budget: a 4-harness hub.Box (carrying Claude twice for legacy v.Models)
	// stays under 64 KiB (pageBytes) for realistic lists and under 128 KiB (agents.snapshot/delta limit)
	// even when all 4 harnesses fill maxOffered (24 KiB each).
	const (
		snapshotPageBudget  = 64 << 10
		snapshotFrameBudget = 128 << 10
	)
	realisticBox := hub.Box{
		Box:       "host",
		Label:     "Host",
		Phase:     "running",
		Kind:      "host",
		Harnesses: []string{"claude", "codex", "agy", "extra"},
		Models:    Choices(syntheticModels(6, 60)),
		ModelsOf: map[string][]hub.ModelChoice{
			"claude": Choices(syntheticModels(6, 60)),
			"codex":  Choices(syntheticModels(15, 60)),
			"agy":    Choices(syntheticModels(15, 0)),
			"extra":  Choices(moderateGot),
		},
	}
	realBoxJSON, err := json.Marshal(realisticBox)
	check(t, err)
	if len(realBoxJSON) > snapshotPageBudget {
		t.Errorf("realistic 4-harness hub.Box is %d bytes, exceeds %d page budget", len(realBoxJSON), snapshotPageBudget)
	}

	maxChoices := Choices(heavyGot)
	worstBox := hub.Box{
		Box:       "host",
		Label:     "Host",
		Phase:     "running",
		Kind:      "host",
		Harnesses: []string{"claude", "codex", "agy", "extra"},
		Models:    maxChoices,
		ModelsOf: map[string][]hub.ModelChoice{
			"claude": maxChoices,
			"codex":  maxChoices,
			"agy":    maxChoices,
			"extra":  maxChoices,
		},
	}
	worstBoxJSON, err := json.Marshal(worstBox)
	check(t, err)
	if len(worstBoxJSON) > snapshotFrameBudget {
		t.Errorf("worst-case 4-harness hub.Box is %d bytes, exceeds %d frame budget", len(worstBoxJSON), snapshotFrameBudget)
	}

	t.Logf("60-model sizes: compact=%dB, moderate(80B desc)=%dB, heavy(256B raw=%dB -> saved=%dB), 4-harness box realistic=%dB, worst=%dB",
		compactBytes, moderateBytes, len(rawHeavy), heavyBytes, len(realBoxJSON), len(worstBoxJSON))
}

// Non-server (built-in) refreshes must never evict previously saved server models,
// even when built-in + saved combined exceeds the 24 KiB maxOffered budget.
func TestNonServerMergePreservesSavedModels(t *testing.T) {
	f := newFixture(t)
	efforts := []string{"low", "medium", "high", "xhigh"}

	// 50 previously saved server models (26-byte IDs and labels, no descriptions).
	saved := make([]adapter.Model, 50)
	for i := range saved {
		saved[i] = adapter.Model{
			Value:   fmt.Sprintf("saved-server-model-id-%04d", i),
			Name:    fmt.Sprintf("Saved Server Model No %04d", i),
			Efforts: efforts,
			Usual:   "high",
		}
	}
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return saveOffered(t.Context(), c, "codex", saved, true)
	}))

	// 100 distinct built-in models (64-byte IDs and labels, no descriptions); combined > 24 KiB.
	builtIn := make([]adapter.Model, 100)
	for i := range builtIn {
		builtIn[i] = adapter.Model{
			Value:   fmt.Sprintf("builtin-model-%04d-%s", i, strings.Repeat("v", 45)),
			Name:    fmt.Sprintf("Built-in Model %04d %s", i, strings.Repeat("n", 44)),
			Efforts: efforts,
			Usual:   "high",
		}
	}
	combined, err := json.Marshal(append(slices.Clone(builtIn), saved...))
	check(t, err)
	if len(combined) <= maxOffered {
		t.Fatalf("combined size = %d, want > %d to exercise overflow", len(combined), maxOffered)
	}

	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return saveOffered(t.Context(), c, "codex", builtIn, false)
	}))
	var raw string
	check(t, f.db.DB.QueryRow("SELECT list FROM harness_lists WHERE harness='codex'").Scan(&raw))
	if len(raw) > maxOffered {
		t.Fatalf("saved list = %d bytes, exceeds maxOffered %d", len(raw), maxOffered)
	}
	got, asked, err := readOffered(t.Context(), f.db.DB, "codex")
	check(t, err)
	if asked {
		t.Fatal("non-server refresh marked asked=true")
	}
	present := make(map[string]bool, len(got))
	for _, m := range got {
		present[m.Value] = true
	}
	for _, want := range saved {
		if !present[want.Value] {
			t.Fatalf("non-server merge evicted previously saved model %q (retained %d total)", want.Value, len(got))
		}
	}
	if len(got) <= len(saved) {
		t.Fatalf("expected additional built-in models in remaining budget, got only %d total", len(got))
	}

	// Bloated overlapping built-in updates for the same 50 saved IDs must also evict zero saved models.
	bloated := make([]adapter.Model, len(saved))
	longEfforts := make([]string, 16)
	for i := range longEfforts {
		longEfforts[i] = fmt.Sprintf("effort-%02d-%s", i, strings.Repeat("e", 30))
	}
	for i, m := range saved {
		bloated[i] = adapter.Model{
			Value:       m.Value,
			Name:        strings.Repeat("N", 64),
			Description: strings.Repeat("D", 256),
			Efforts:     longEfforts,
			Usual:       longEfforts[0],
		}
	}
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return saveOffered(t.Context(), c, "codex", bloated, false)
	}))
	gotBloated, _, err := readOffered(t.Context(), f.db.DB, "codex")
	check(t, err)
	present = make(map[string]bool, len(gotBloated))
	for _, m := range gotBloated {
		present[m.Value] = true
	}
	for _, want := range saved {
		if !present[want.Value] {
			t.Fatalf("bloated non-server update evicted saved model %q", want.Value)
		}
	}

	// Authoritative server=true replacement still removes obsolete models.
	replacement := []adapter.Model{{Value: "only-now", Name: "Only Now"}}
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return saveOffered(t.Context(), c, "codex", replacement, true)
	}))
	afterServer, asked, err := readOffered(t.Context(), f.db.DB, "codex")
	check(t, err)
	if !asked || len(afterServer) != 1 || afterServer[0].Value != "only-now" {
		t.Fatalf("server replacement = (%+v, asked=%v), want [only-now], true", afterServer, asked)
	}
}

// Verify fitBoxModels enforces maxBoxBytes on populated boxes (including 64 max-length
// bind mounts and 3/4 harnesses with 60-100 models), shedding descriptions across harnesses
// before trimming any selectable model, while keeping v.Models synchronized with v.ModelsOf["claude"].
func TestFitBoxModelsBudget(t *testing.T) {
	efforts := []string{"low", "medium", "high", "xhigh"}
	makeChoices := func(prefix string, n, idLen, nameLen, descLen int) []hub.ModelChoice {
		out := make([]hub.ModelChoice, n)
		desc := strings.Repeat("d", descLen)
		for i := range n {
			id := fmt.Sprintf("%s-%03d-%s", prefix, i, strings.Repeat("x", max(0, idLen-len(prefix)-5)))
			name := fmt.Sprintf("%s %03d %s", prefix, i, strings.Repeat("N", max(0, nameLen-len(prefix)-5)))
			out[i] = hub.ModelChoice{Value: id, Name: name, Description: desc, Efforts: efforts, DefaultEffort: "high"}
		}
		return out
	}
	var mounts []hub.BindMount
	for i := range 32 {
		p := fmt.Sprintf("/work/%02d/%s", i, strings.Repeat("a", 246))
		mounts = append(mounts, hub.BindMount{Path: p, At: "/mnt/host" + p, Write: true})
		r := fmt.Sprintf("/old/%02d/%s", i, strings.Repeat("b", 247))
		mounts = append(mounts, hub.BindMount{Path: r, At: "/mnt/host" + r, State: "removed"})
	}

	// Case 1: 3-harness box with 60 Claude + 100 Codex + 100 Agy + 64 bind mounts (> 128 KiB raw).
	claudeList := makeChoices("c", 60, 26, 46, 256)
	codexList := makeChoices("x", 100, 26, 26, 256)
	agyList := makeChoices("a", 100, 102, 62, 0)
	v := hub.Box{
		Box: "b-1", Label: "Heavy", Phase: "running",
		Harnesses:  []string{"claude", "codex", "agy"},
		BindMounts: mounts,
		Models:     claudeList,
		ModelsOf:   map[string][]hub.ModelChoice{"claude": claudeList, "codex": codexList, "agy": agyList},
	}
	before, err := json.Marshal(v)
	check(t, err)
	if len(before) <= 128<<10 {
		t.Fatalf("raw 3-harness box = %d bytes, expected > 128 KiB to reproduce overflow", len(before))
	}
	fitBoxModels(&v)
	after, err := json.Marshal(v)
	check(t, err)
	if len(after) > maxBoxBytes {
		t.Fatalf("fitted 3-harness box = %d bytes, exceeds maxBoxBytes %d", len(after), maxBoxBytes)
	}
	if len(v.ModelsOf["claude"]) != 60 || len(v.ModelsOf["codex"]) != 100 || len(v.ModelsOf["agy"]) != 100 {
		t.Fatalf("description shedding should preserve all 260 selectable models, got claude=%d codex=%d agy=%d",
			len(v.ModelsOf["claude"]), len(v.ModelsOf["codex"]), len(v.ModelsOf["agy"]))
	}
	if !reflect.DeepEqual(v.Models, v.ModelsOf["claude"]) {
		t.Fatal("v.Models diverged from v.ModelsOf[\"claude\"]")
	}

	// Case 2: Extreme 4-harness description-free overflow forces Stage 2 fair tail trimming.
	huge := func(p string) []hub.ModelChoice { return makeChoices(p, 100, 102, 62, 0) }
	cHuge := huge("c")
	v4 := hub.Box{
		Box: "b-2", Label: "Extreme", Phase: "running",
		Harnesses:  []string{"claude", "codex", "agy", "extra"},
		BindMounts: mounts,
		Models:     cHuge,
		ModelsOf:   map[string][]hub.ModelChoice{"claude": cHuge, "codex": huge("x"), "agy": huge("a"), "extra": huge("g")},
	}
	before4, err := json.Marshal(v4)
	check(t, err)
	if len(before4) <= 128<<10 {
		t.Fatalf("raw 4-harness box = %d bytes, expected > 128 KiB", len(before4))
	}
	fitBoxModels(&v4)
	after4, err := json.Marshal(v4)
	check(t, err)
	if len(after4) > maxBoxBytes {
		t.Fatalf("fitted 4-harness box = %d bytes, exceeds maxBoxBytes %d", len(after4), maxBoxBytes)
	}
	if !reflect.DeepEqual(v4.Models, v4.ModelsOf["claude"]) {
		t.Fatal("v4.Models diverged from v4.ModelsOf[\"claude\"]")
	}
	for _, k := range []string{"claude", "codex", "agy", "extra"} {
		if len(v4.ModelsOf[k]) == 0 {
			t.Errorf("harness %q completely emptied during fair trimming", k)
		}
	}
	t.Logf("fitBoxModels: 3-harness %dB -> %dB (all 260 models kept); 4-harness extreme %dB -> %dB",
		len(before), len(after), len(before4), len(after4))
}

// Historical >24 KiB description-free lists copied by ext_0027_harness_lists.sql
// (with asked=0) must never lose saved identities on either non-server saveOffered
// or agent-start addOffered, while authoritative server=true replacement still caps
// at maxOffered.
func TestHistoricalSavedListPreserved(t *testing.T) {
	f := newFixture(t)
	_, k := f.claudeAgent(t)
	efforts := []string{"low", "medium", "high", "xhigh"}

	// Reproduce a historical 120-entry description-free list (~30.8 KiB > 24 KiB),
	// migrated into harness_lists with asked=0.
	historical := make([]adapter.Model, 120)
	for i := range historical {
		historical[i] = adapter.Model{
			Value:   fmt.Sprintf("hist-model-%03d-%s", i, strings.Repeat("v", 113)),
			Name:    fmt.Sprintf("Hist Model %03d %s", i, strings.Repeat("n", 49)),
			Efforts: efforts,
			Usual:   "high",
		}
	}
	rawHist, err := json.Marshal(historical)
	check(t, err)
	if len(rawHist) <= 30<<10 {
		t.Fatalf("historical fixture = %d bytes, expected > 30 KiB", len(rawHist))
	}
	seedHistorical := func() {
		t.Helper()
		f.exec(t, `INSERT INTO harness_lists(harness,list,asked) VALUES('claude',?,0)
			ON CONFLICT DO UPDATE SET list=excluded.list,asked=excluded.asked`, string(rawHist))
	}
	assertAllHistoricalKept := func(what string) {
		t.Helper()
		got, asked, err := readOffered(t.Context(), f.db.DB, "claude")
		check(t, err)
		if asked {
			t.Fatalf("%s: asked = true, want false", what)
		}
		if len(got) != len(historical) {
			t.Fatalf("%s: retained %d identities, want all %d (0 lost)", what, len(got), len(historical))
		}
		if !reflect.DeepEqual(got, historical) {
			t.Fatalf("%s: historical saved list was altered", what)
		}
	}

	// 1. saveOffered(..., server=false) with 1 unrelated new built-in model.
	seedHistorical()
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return saveOffered(t.Context(), c, "claude", []adapter.Model{{Value: "new-builtin-1", Name: "New Built-in 1"}}, false)
	}))
	assertAllHistoricalKept("saveOffered(server=false) with 1 new model")

	// 2. saveOffered(..., server=false) with overlapping bloated updates + 50 new models.
	bloatedAndNew := make([]adapter.Model, 0, 60)
	for i := range 10 {
		bloatedAndNew = append(bloatedAndNew, adapter.Model{
			Value:       historical[i].Value,
			Name:        historical[i].Name,
			Description: strings.Repeat("D", 256),
			Efforts:     append(slices.Clone(efforts), "max"),
			Usual:       "high",
		})
	}
	for i := range 50 {
		bloatedAndNew = append(bloatedAndNew, adapter.Model{
			Value:   fmt.Sprintf("extra-builtin-%03d", i),
			Name:    fmt.Sprintf("Extra Built-in %03d", i),
			Efforts: efforts,
			Usual:   "high",
		})
	}
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return saveOffered(t.Context(), c, "claude", bloatedAndNew, false)
	}))
	assertAllHistoricalKept("saveOffered(server=false) with overlapping bloated + 50 new models")

	// 3. addOffered (asked=0) with 1 new model and with 50 new models.
	for name, incoming := range map[string][]adapter.Model{
		"1 new model":   {{Value: "agent-reported-1", Name: "Agent Reported 1"}},
		"50 new models": syntheticModels(50, 80),
	} {
		seedHistorical()
		payload, err := json.Marshal(struct {
			Models []adapter.Model `json:"models"`
		}{Models: incoming})
		check(t, err)
		check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
			return addOffered(t.Context(), c, k, payload)
		}))
		assertAllHistoricalKept("addOffered with " + name)
	}

	// 4. addOffered on a normal <= 24 KiB list preserves all saved identities in order
	// and admits new models within the remaining budget.
	f.exec(t, "DELETE FROM harness_lists WHERE harness='claude'")
	normalSaved := syntheticModels(40, 80)
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return saveOffered(t.Context(), c, "claude", normalSaved, false)
	}))
	manyAdded := make([]adapter.Model, 100)
	for i := range manyAdded {
		manyAdded[i] = adapter.Model{
			Value:       fmt.Sprintf("added-agent-model-%03d-%s", i, strings.Repeat("a", 40)),
			Name:        fmt.Sprintf("Added Agent Model %03d %s", i, strings.Repeat("b", 40)),
			Description: strings.Repeat("d", 128),
			Efforts:     efforts,
			Usual:       "high",
		}
	}
	addPayload, err := json.Marshal(struct {
		Models []adapter.Model `json:"models"`
	}{Models: manyAdded})
	check(t, err)
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return addOffered(t.Context(), c, k, addPayload)
	}))
	var rawNormal string
	check(t, f.db.DB.QueryRow("SELECT list FROM harness_lists WHERE harness='claude'").Scan(&rawNormal))
	if len(rawNormal) > maxOffered {
		t.Fatalf("normal addOffered list = %d bytes, exceeds maxOffered %d", len(rawNormal), maxOffered)
	}
	gotNormal, asked, err := readOffered(t.Context(), f.db.DB, "claude")
	check(t, err)
	if asked {
		t.Fatal("addOffered marked asked=true")
	}
	if len(gotNormal) <= len(normalSaved) {
		t.Fatalf("expected additional models in remaining budget, got %d total (saved=%d)", len(gotNormal), len(normalSaved))
	}
	for i, want := range normalSaved {
		if gotNormal[i].Value != want.Value {
			t.Fatalf("normal addOffered altered saved model at %d: got %q, want %q", i, gotNormal[i].Value, want.Value)
		}
	}

	// 5. Authoritative server=true replacement still replaces the historical >24 KiB list
	// and enforces the 24 KiB maxOffered ceiling.
	seedHistorical()
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return saveOffered(t.Context(), c, "claude", historical, true)
	}))
	var rawReplaced string
	check(t, f.db.DB.QueryRow("SELECT list FROM harness_lists WHERE harness='claude'").Scan(&rawReplaced))
	if len(rawReplaced) > maxOffered {
		t.Fatalf("server=true replacement = %d bytes, exceeds maxOffered %d", len(rawReplaced), maxOffered)
	}
	gotReplaced, asked, err := readOffered(t.Context(), f.db.DB, "claude")
	check(t, err)
	if !asked || len(gotReplaced) == 0 || len(gotReplaced) >= len(historical) {
		t.Fatalf("server=true replacement got %d entries (asked=%v), expected truncated authoritative list", len(gotReplaced), asked)
	}
}

// Verify fitBoxModels handles non-model metadata exceeding maxBoxBytes (stripping all
// models to 0 bytes of overhead without panic/loop), legacy-only v.Models, detached
// v.Models, and 4-harness boxes carrying a historical >24 KiB Claude list.
func TestFitBoxModelsEdgeCases(t *testing.T) {
	efforts := []string{"low", "medium", "high", "xhigh"}
	makeChoices := func(prefix string, n, idLen, nameLen, descLen int) []hub.ModelChoice {
		out := make([]hub.ModelChoice, n)
		desc := strings.Repeat("d", descLen)
		for i := range n {
			id := fmt.Sprintf("%s-%03d-%s", prefix, i, strings.Repeat("x", max(0, idLen-len(prefix)-5)))
			name := fmt.Sprintf("%s %03d %s", prefix, i, strings.Repeat("N", max(0, nameLen-len(prefix)-5)))
			out[i] = hub.ModelChoice{Value: id, Name: name, Description: desc, Efforts: efforts, DefaultEffort: "high"}
		}
		return out
	}

	// 1. Non-model metadata alone exceeds maxBoxBytes (64 escaped '&' bind mounts ~192 KiB).
	var escapedMounts []hub.BindMount
	for i := range launch.MaxBinds {
		p := fmt.Sprintf("/w/%02d/%s", i, strings.Repeat("&", 245))
		escapedMounts = append(escapedMounts, hub.BindMount{Path: p, At: "/mnt/host" + p, Write: true})
		r := fmt.Sprintf("/r/%02d/%s", i, strings.Repeat("&", 245))
		escapedMounts = append(escapedMounts, hub.BindMount{Path: r, At: "/mnt/host" + r, State: "removed"})
	}
	zeroModelBox := hub.Box{
		Box: "b-esc", Label: "Escaped", Phase: "running",
		Harnesses:  []string{"claude", "codex", "agy"},
		BindMounts: escapedMounts,
	}
	zeroModelRaw, err := json.Marshal(zeroModelBox)
	check(t, err)
	if len(zeroModelRaw) <= maxBoxBytes {
		t.Fatalf("escaped metadata-only box = %d bytes, expected > %d", len(zeroModelRaw), maxBoxBytes)
	}

	withAll := zeroModelBox
	cList := makeChoices("c", 60, 26, 46, 256)
	withAll.Models = cList
	withAll.ModelsOf = map[string][]hub.ModelChoice{
		"claude": cList,
		"codex":  makeChoices("x", 100, 26, 26, 256),
		"agy":    makeChoices("a", 100, 102, 62, 0),
	}
	fitBoxModels(&withAll)
	if withAll.ModelsOf != nil || withAll.Models != nil {
		t.Fatalf("expected all models stripped when metadata exceeds maxBoxBytes, got ModelsOf=%d Models=%d",
			len(withAll.ModelsOf), len(withAll.Models))
	}
	afterAll, err := json.Marshal(withAll)
	check(t, err)
	if len(afterAll) != len(zeroModelRaw) {
		t.Fatalf("expected 0 bytes of model overhead, got %d vs zero-model %d", len(afterAll), len(zeroModelRaw))
	}

	legacyOnlyEsc := zeroModelBox
	legacyOnlyEsc.Models = makeChoices("c", 60, 26, 46, 128)
	fitBoxModels(&legacyOnlyEsc)
	if legacyOnlyEsc.Models != nil || legacyOnlyEsc.ModelsOf != nil {
		t.Fatalf("expected legacy-only models stripped when metadata exceeds maxBoxBytes, got Models=%d", len(legacyOnlyEsc.Models))
	}
	afterLegacyEsc, err := json.Marshal(legacyOnlyEsc)
	check(t, err)
	if len(afterLegacyEsc) != len(zeroModelRaw) {
		t.Fatalf("expected 0 bytes of legacy model overhead, got %d vs zero-model %d", len(afterLegacyEsc), len(zeroModelRaw))
	}

	// 2. Legacy-only v.Models (v.ModelsOf == nil) under normal metadata:
	// Case A sheds tail descriptions without dropping models or mutating caller's slice.
	var normalMounts []hub.BindMount
	for i := range launch.MaxBinds {
		p := fmt.Sprintf("/work/%02d/%s", i, strings.Repeat("a", 246))
		normalMounts = append(normalMounts, hub.BindMount{Path: p, At: "/mnt/host" + p, Write: true})
		r := fmt.Sprintf("/old/%02d/%s", i, strings.Repeat("b", 247))
		normalMounts = append(normalMounts, hub.BindMount{Path: r, At: "/mnt/host" + r, State: "removed"})
	}
	legacyWithDesc := makeChoices("leg", 240, 26, 46, 256)
	vLegacyDesc := hub.Box{Box: "b-leg-desc", Label: "Legacy", Phase: "running", BindMounts: normalMounts, Models: legacyWithDesc}
	rawLegDesc, err := json.Marshal(vLegacyDesc)
	check(t, err)
	if len(rawLegDesc) <= maxBoxBytes {
		t.Fatalf("legacyWithDesc raw = %d, expected > %d", len(rawLegDesc), maxBoxBytes)
	}
	fitBoxModels(&vLegacyDesc)
	afterLegDesc, err := json.Marshal(vLegacyDesc)
	check(t, err)
	if len(afterLegDesc) > maxBoxBytes {
		t.Fatalf("fitted legacyWithDesc = %d, exceeds %d", len(afterLegDesc), maxBoxBytes)
	}
	if len(vLegacyDesc.Models) != len(legacyWithDesc) {
		t.Fatalf("legacy description shedding dropped models: got %d, want %d", len(vLegacyDesc.Models), len(legacyWithDesc))
	}
	if vLegacyDesc.Models[0].Description == "" || vLegacyDesc.Models[len(vLegacyDesc.Models)-1].Description != "" {
		t.Fatalf("expected tail-first legacy description shedding: first=%d last=%d",
			len(vLegacyDesc.Models[0].Description), len(vLegacyDesc.Models[len(vLegacyDesc.Models)-1].Description))
	}
	if legacyWithDesc[len(legacyWithDesc)-1].Description == "" {
		t.Fatal("fitBoxModels mutated caller's v.Models slice")
	}

	// Case B: description-free legacy-only v.Models trims trailing entries to fit maxBoxBytes.
	legacyBare := makeChoices("bare", 450, 102, 62, 0)
	vLegacyBare := hub.Box{Box: "b-leg-bare", Label: "Legacy Bare", Phase: "running", BindMounts: normalMounts, Models: legacyBare}
	rawLegBare, err := json.Marshal(vLegacyBare)
	check(t, err)
	if len(rawLegBare) <= maxBoxBytes {
		t.Fatalf("legacyBare raw = %d, expected > %d", len(rawLegBare), maxBoxBytes)
	}
	fitBoxModels(&vLegacyBare)
	afterLegBare, err := json.Marshal(vLegacyBare)
	check(t, err)
	if len(afterLegBare) > maxBoxBytes || len(vLegacyBare.Models) == 0 {
		t.Fatalf("fitted legacyBare = %d bytes (%d models), want <= %d and > 0", len(afterLegBare), len(vLegacyBare.Models), maxBoxBytes)
	}

	// 3. Detached v.Models alongside non-legacy v.ModelsOf still fits within maxBoxBytes.
	vDetached := hub.Box{
		Box: "b-det", Label: "Detached", Phase: "running",
		BindMounts: normalMounts,
		Models:     makeChoices("det", 450, 102, 62, 0),
		ModelsOf:   map[string][]hub.ModelChoice{"codex": makeChoices("x", 60, 26, 26, 128)},
	}
	fitBoxModels(&vDetached)
	afterDet, err := json.Marshal(vDetached)
	check(t, err)
	if len(afterDet) > maxBoxBytes {
		t.Fatalf("fitted detached box = %d bytes, exceeds %d", len(afterDet), maxBoxBytes)
	}

	// 4. 4-harness box with historical 120-entry (~30.8 KiB) Claude list + 3 harnesses + 64 normal bind mounts.
	histChoices := makeChoices("hist", 120, 128, 64, 0)
	v4Hist := hub.Box{
		Box: "b-4h", Label: "Four Harnesses", Phase: "running",
		Harnesses:  []string{"claude", "codex", "agy", "extra"},
		BindMounts: normalMounts,
		Models:     histChoices,
		ModelsOf: map[string][]hub.ModelChoice{
			"claude": histChoices,
			"codex":  makeChoices("x", 100, 26, 26, 128),
			"agy":    makeChoices("a", 100, 102, 62, 0),
			"extra":  makeChoices("g", 60, 40, 40, 80),
		},
	}
	fitBoxModels(&v4Hist)
	after4Hist, err := json.Marshal(v4Hist)
	check(t, err)
	if len(after4Hist) > maxBoxBytes {
		t.Fatalf("fitted 4-harness historical box = %d bytes, exceeds %d", len(after4Hist), maxBoxBytes)
	}
	if !reflect.DeepEqual(v4Hist.Models, v4Hist.ModelsOf["claude"]) {
		t.Fatal("v4Hist.Models diverged from v4Hist.ModelsOf[\"claude\"]")
	}
	for _, k := range []string{"claude", "codex", "agy", "extra"} {
		if len(v4Hist.ModelsOf[k]) == 0 {
			t.Errorf("4-harness historical box emptied harness %q", k)
		}
	}
}

// Verify real SQLite persistence (historical >24 KiB Claude list preserved through
// addOffered and saveOffered(server=false), plus saveOffered(server=true) for Codex
// and Agy) flows cleanly through Listed into a <= maxBoxBytes hub.Box with 64 bind mounts.
func TestPersistedListsThroughListed(t *testing.T) {
	f := newFixture(t)
	_, k := f.claudeAgent(t)
	efforts := []string{"low", "medium", "high", "xhigh"}

	// Seed historical 120-entry (~30.8 KiB) Claude list with asked=0 and exercise
	// both non-authoritative merge paths (addOffered and saveOffered(server=false)).
	hist := make([]adapter.Model, 120)
	for i := range hist {
		hist[i] = adapter.Model{
			Value:   fmt.Sprintf("hist-model-%03d-%s", i, strings.Repeat("v", 113)),
			Name:    fmt.Sprintf("Hist Model %03d %s", i, strings.Repeat("n", 49)),
			Efforts: efforts,
			Usual:   "high",
		}
	}
	rawHist, err := json.Marshal(hist)
	check(t, err)
	f.exec(t, `INSERT INTO harness_lists(harness,list,asked) VALUES('claude',?,0)`, string(rawHist))
	addPayload, err := json.Marshal(struct {
		Models []adapter.Model `json:"models"`
	}{Models: []adapter.Model{{Value: "agent-new-1", Name: "Agent New 1"}}})
	check(t, err)
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error { return addOffered(t.Context(), c, k, addPayload) }))
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
		return saveOffered(t.Context(), c, "claude", []adapter.Model{{Value: "builtin-new-1", Name: "Built-in New 1"}}, false)
	}))
	gotClaude, _, err := readOffered(t.Context(), f.db.DB, "claude")
	check(t, err)
	if len(gotClaude) != 120 {
		t.Fatalf("historical Claude list lost entries through addOffered/saveOffered: got %d, want 120", len(gotClaude))
	}

	// Persist Codex (100 heavy models) and Agy (100 models) through saveOffered(server=true).
	codexIn := make([]adapter.Model, 100)
	agyIn := make([]adapter.Model, 100)
	for i := range 100 {
		codexIn[i] = adapter.Model{
			Value:       fmt.Sprintf("x-%03d-%s", i, strings.Repeat("x", 20)),
			Name:        fmt.Sprintf("X %03d %s", i, strings.Repeat("N", 20)),
			Description: strings.Repeat("d", 256),
			Efforts:     efforts,
			Usual:       "high",
		}
		agyIn[i] = adapter.Model{
			Value:   fmt.Sprintf("a-%03d-%s", i, strings.Repeat("x", 96)),
			Name:    fmt.Sprintf("A %03d %s", i, strings.Repeat("N", 56)),
			Efforts: efforts,
			Usual:   "high",
		}
	}
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error { return saveOffered(t.Context(), c, "codex", codexIn, true) }))
	check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error { return saveOffered(t.Context(), c, "agy", agyIn, true) }))
	for _, h := range []string{"codex", "agy"} {
		var raw string
		check(t, f.db.DB.QueryRow("SELECT list FROM harness_lists WHERE harness=?", h).Scan(&raw))
		if len(raw) > maxOffered {
			t.Fatalf("%s persisted list = %d bytes, exceeds maxOffered %d", h, len(raw), maxOffered)
		}
	}

	// Create a running 3-harness box with 32 active + 32 removed normal 256-byte bind mounts.
	dir := t.TempDir()
	home, conf, data, runtime, stateDir := filepath.Join(dir, "home"), filepath.Join(dir, "config"), filepath.Join(dir, "data"), filepath.Join(dir, "runtime"), filepath.Join(dir, "state")
	f.exec(t, `INSERT INTO boxes(id,label,created_at,home,config_home,data_home,runtime_dir,state_dir,phase,create_device,create_key,create_label,create_harnesses)
		VALUES('b-persist','Persisted',2,?,?,?,?,?,'creating','dev','k-p','Persisted','["claude","codex","agy"]')`,
		home, conf, data, runtime, stateDir)
	f.exec(t, `INSERT INTO box_settings(box,revision,program,harnesses,picks,state_dir,protect)
		VALUES('b-persist',1,'p','["claude","codex","agy"]','[]',?,'[]')`, stateDir)
	f.exec(t, `UPDATE boxes SET phase='running',desired_revision=1,launch_revision=1 WHERE id='b-persist'`)
	f.exec(t, `INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at) VALUES('b-persist','i-p',1,1,1)`)

	var configured []launch.Bind
	var reported []launch.BindMount
	for i := range launch.MaxBinds {
		p := fmt.Sprintf("/work/%02d/%s", i, strings.Repeat("a", 246))
		configured = append(configured, launch.Bind{Path: p, Write: true})
		r := fmt.Sprintf("/old/%02d/%s", i, strings.Repeat("b", 247))
		reported = append(reported, launch.BindMount{Bind: launch.Bind{Path: r}, Given: true})
	}
	check(t, launch.WriteBindMounts(conf, "b-persist", configured))
	reportPath := launch.BindReportPath(runtime, "b-persist")
	check(t, os.MkdirAll(filepath.Dir(reportPath), 0o700))
	reportJSON, err := json.Marshal(launch.BindReport{Invocation: "inv-p", Mounts: reported})
	check(t, err)
	check(t, os.WriteFile(reportPath, reportJSON, 0o600))

	gotBoxes, err := Listed(t.Context(), f.db)
	check(t, err)
	idx := slices.IndexFunc(gotBoxes, func(b hub.Box) bool { return b.Box == "b-persist" })
	if idx < 0 {
		t.Fatal("b-persist missing from Listed")
	}
	box := gotBoxes[idx]
	rawBox, err := json.Marshal(box)
	check(t, err)
	if len(rawBox) > maxBoxBytes {
		t.Fatalf("Listed box = %d bytes, exceeds maxBoxBytes %d", len(rawBox), maxBoxBytes)
	}
	if len(box.BindMounts) != 2*launch.MaxBinds {
		t.Fatalf("Listed box has %d bind mounts, want %d", len(box.BindMounts), 2*launch.MaxBinds)
	}
	if !reflect.DeepEqual(box.Models, box.ModelsOf["claude"]) {
		t.Fatal("Listed box.Models diverged from box.ModelsOf[\"claude\"]")
	}
	for _, h := range []string{"claude", "codex", "agy"} {
		if len(box.ModelsOf[h]) == 0 {
			t.Errorf("Listed box emptied harness %q", h)
		}
	}
}

// Verify Manager.changed fits models only once after final router/bind metadata is assembled:
// a running box whose preliminary records.view output (with Router:"recovering") exceeds
// maxBoxBytes by a few bytes must keep all selectable models intact once Router is cleared
// for an open router, while Listed still fits the recovering startup view within maxBoxBytes.
func TestChangedDoesNotTrimPrematurely(t *testing.T) {
	m, f := manager(t)
	dir := t.TempDir()
	id := "b-01234567890123456789012345"
	home, conf, data, runtime, stateDir := filepath.Join(dir, "home"), filepath.Join(dir, "config"), filepath.Join(dir, "data"), filepath.Join(dir, "runtime"), filepath.Join(dir, "state")

	f.exec(t, `INSERT INTO boxes(id,label,created_at,home,config_home,data_home,runtime_dir,state_dir,phase,create_device,create_key,create_label,create_harnesses)
		VALUES(?,'Heavy Box',1,?,?,?,?,?,'creating','dev','k-b3','Heavy Box','["claude","codex","agy"]')`,
		id, home, conf, data, runtime, stateDir)
	f.exec(t, `INSERT INTO box_settings(box,revision,program,harnesses,picks,state_dir,protect)
		VALUES(?,1,'p','["claude","codex","agy"]','[]',?,'[]')`, id, stateDir)
	f.exec(t, `UPDATE boxes SET phase='running',desired_revision=1,launch_revision=1 WHERE id=?`, id)
	f.exec(t, `INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at) VALUES(?,'i-b3',1,1,1)`, id)

	var configured []launch.Bind
	var reported []launch.BindMount
	for i := range launch.MaxBinds {
		p := fmt.Sprintf("/work/%02d/%s", i, strings.Repeat("a", 246))
		configured = append(configured, launch.Bind{Path: p, Write: true})
		r := fmt.Sprintf("/old/%02d/%s", i, strings.Repeat("b", 247))
		reported = append(reported, launch.BindMount{Bind: launch.Bind{Path: r}, Given: true})
	}
	check(t, launch.WriteBindMounts(conf, id, configured))
	reportPath := launch.BindReportPath(runtime, id)
	check(t, os.MkdirAll(filepath.Dir(reportPath), 0o700))
	reportJSON, err := json.Marshal(launch.BindReport{Invocation: "inv-b3", Mounts: reported})
	check(t, err)
	check(t, os.WriteFile(reportPath, reportJSON, 0o600))

	makeList := func(prefix string, n, idLen, nameLen int, efforts []string, usual string) []adapter.Model {
		out := make([]adapter.Model, n)
		for i := range n {
			out[i] = adapter.Model{
				Value:   fmt.Sprintf("%s-%03d-%s", prefix, i, strings.Repeat("v", max(0, idLen-len(prefix)-5))),
				Name:    fmt.Sprintf("%s %03d %s", prefix, i, strings.Repeat("N", max(0, nameLen-len(prefix)-5))),
				Efforts: efforts,
				Usual:   usual,
			}
		}
		return out
	}
	claudeEfforts := []string{
		"effort-level-1", "effort-level-2", "effort-level-3", "effort-level-4",
		"effort-level-5", "effort-level-6", "effort-level-7", "effort-level-8",
	}
	codexEfforts := []string{"low", "medium", "high", "xhigh"}
	claudeList := makeList("c", 60, 128, 64, claudeEfforts, "effort-level-1")
	codexList := makeList("x", 100, 100, 56, codexEfforts, "high")
	agyList := makeList("a", 100, 128, 64, nil, "")

	saveAll := func() {
		t.Helper()
		check(t, f.db.Tx(t.Context(), func(c *sql.Conn) error {
			if err := saveOffered(t.Context(), c, "claude", claudeList, true); err != nil {
				return err
			}
			if err := saveOffered(t.Context(), c, "codex", codexList, true); err != nil {
				return err
			}
			return saveOffered(t.Context(), c, "agy", agyList, true)
		}))
	}
	saveAll()
	for h, wantN := range map[string]int{"claude": 60, "codex": 100, "agy": 100} {
		saved, _, err := readOffered(t.Context(), f.db.DB, h)
		check(t, err)
		if len(saved) != wantN {
			t.Fatalf("%s saved %d models, want %d within maxOffered", h, len(saved), wantN)
		}
	}

	// Tune the final Agy model's display name so the preliminary recovering view exceeds
	// maxBoxBytes by ~5 bytes while the final open-router view (which clears Router:"recovering",
	// saving 22 bytes) fits intact within maxBoxBytes.
	prelim, err := records{f.db}.view(t.Context(), id, nil)
	check(t, err)
	prelimRaw, err := json.Marshal(prelim)
	check(t, err)
	if delta := len(prelimRaw) - (maxBoxBytes + 5); delta > 0 {
		for _, list := range [][]adapter.Model{agyList, codexList} {
			for i := len(list) - 1; i >= 0 && delta > 0; i-- {
				cut := min(delta, len(list[i].Name)-1)
				list[i].Name = list[i].Name[:len(list[i].Name)-cut]
				delta -= cut
			}
		}
		saveAll()
		prelim, err = records{f.db}.view(t.Context(), id, nil)
		check(t, err)
		prelimRaw, err = json.Marshal(prelim)
		check(t, err)
	}
	if len(prelimRaw) <= maxBoxBytes || len(prelimRaw) > maxBoxBytes+15 {
		t.Fatalf("preliminary recovering view = %d bytes, want in (%d, %d]", len(prelimRaw), maxBoxBytes, maxBoxBytes+15)
	}
	// Confirm premature fitting on the preliminary view would have dropped a selectable model.
	premature := prelim
	fitBoxModels(&premature)
	if len(premature.ModelsOf["claude"]) == 60 && len(premature.ModelsOf["codex"]) == 100 && len(premature.ModelsOf["agy"]) == 100 {
		t.Fatalf("expected premature fitBoxModels on preliminary view (%d bytes) to drop at least one model", len(prelimRaw))
	}

	// With an open router, Manager.changed clears Router:"recovering" before fitting once,
	// so all 260 selectable models survive intact within maxBoxBytes.
	var published []hub.Box
	m.OnChange(func(b hub.Box) { published = append(published, b) })
	open := &router{ctx: t.Context(), client: client.New("", "")}
	m.routers[id] = open
	defer delete(m.routers, id)
	m.changed(id, nil)
	if len(published) != 1 {
		t.Fatalf("Manager.changed published %d boxes, want 1", len(published))
	}
	got := published[0]
	gotRaw, err := json.Marshal(got)
	check(t, err)
	if got.Router != "" {
		t.Fatalf("published Router = %q, want empty", got.Router)
	}
	if len(gotRaw) > maxBoxBytes {
		t.Fatalf("published box = %d bytes, exceeds maxBoxBytes %d", len(gotRaw), maxBoxBytes)
	}
	if len(got.ModelsOf["claude"]) != 60 || len(got.ModelsOf["codex"]) != 100 || len(got.ModelsOf["agy"]) != 100 {
		t.Fatalf("Manager.changed prematurely trimmed models: claude=%d codex=%d agy=%d (want 60/100/100)",
			len(got.ModelsOf["claude"]), len(got.ModelsOf["codex"]), len(got.ModelsOf["agy"]))
	}
	if !reflect.DeepEqual(got.Models, got.ModelsOf["claude"]) {
		t.Fatal("published Models diverged from ModelsOf[\"claude\"]")
	}

	// Listed (startup view, where Router:"recovering" is final) still fits within maxBoxBytes.
	listedBoxes, err := Listed(t.Context(), f.db)
	check(t, err)
	idx := slices.IndexFunc(listedBoxes, func(b hub.Box) bool { return b.Box == id })
	if idx < 0 {
		t.Fatalf("box %s missing from Listed", id)
	}
	listedRaw, err := json.Marshal(listedBoxes[idx])
	check(t, err)
	if len(listedRaw) > maxBoxBytes {
		t.Fatalf("Listed recovering box = %d bytes, exceeds maxBoxBytes %d", len(listedRaw), maxBoxBytes)
	}
	t.Logf("B3 single-pass fitting: preliminary recovering=%dB -> open published=%dB (all 260 models kept); Listed recovering=%dB",
		len(prelimRaw), len(gotRaw), len(listedRaw))
}
