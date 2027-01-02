package boxes

import (
	"database/sql"
	"encoding/json"
	"fmt"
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
