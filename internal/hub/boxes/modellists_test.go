package boxes

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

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
