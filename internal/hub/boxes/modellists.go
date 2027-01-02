package boxes

// The models that each harness offers a new agent: one list for the host and all boxes, whose
// programs and logins are the host's.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"

	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/boxes/adapter"
)

// maxOffered caps a harness's saved model list in harness_lists.
const maxOffered = 24 << 10

// maxBoxBytes is the serialized hub.Box target that fitBoxModels trims model lists
// toward so model metadata never pushes a single-box agents.snapshot/page/delta
// frame past api/outbound.go's 128 KiB hard limit (leaving 8 KiB for envelope
// metadata). Non-model box fields are left intact by fitBoxModels.
const maxBoxBytes = 120 << 10

// offered is a harness's list. A damaged one offers nothing, and the log says so: agents start
// without one.
func (r records) offered(ctx context.Context, harness string) ([]adapter.Model, error) {
	list, _, err := readOffered(ctx, r.db.DB, harness)
	return list, err
}

// readOffered also says whether the harness's own server answered when it was last asked.
func readOffered(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, harness string) (list []adapter.Model, asked bool, err error) {
	var said string
	err = db.QueryRowContext(ctx, "SELECT list,asked FROM harness_lists WHERE harness=?", harness).Scan(&said, &asked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if err := json.Unmarshal([]byte(said), &list); err != nil {
		log.Printf("no models of %s are offered, the saved list can't be read: %v", harness, err)
		return nil, false, nil
	}
	return list, asked, nil
}

// usualEffort is the effort that goes with a model where none is picked, or "" if the harness
// lists none for it. Codex would take the one in config.toml, which is for the model there: with
// another it can turn that model's reasoning off (measured with 0.177.3).
func (r records) usualEffort(ctx context.Context, harness, model string) (string, error) {
	list, err := r.offered(ctx, harness)
	m, _ := listedModel(list, model)
	return m.Usual, err
}

// addOffered adds what an agent's harness lists as the agent starts. That can be the list built
// into an older program, or into one without network, and nothing in it says so. So it takes no
// model out and changes none, and it adds none once the harness's server has told them all.
func addOffered(ctx context.Context, c *sql.Conn, k child, payload []byte) error {
	var said struct{ Models []adapter.Model }
	json.Unmarshal(payload, &said) // what is damaged is as if it weren't said
	if len(said.Models) == 0 {
		return nil
	}
	var harness string
	if err := c.QueryRowContext(ctx, "SELECT harness FROM box_starts WHERE box=? AND job=?", k.Box, k.Job).Scan(&harness); err != nil {
		return err
	}
	had, asked, err := readOffered(ctx, c, harness)
	if err != nil || asked {
		return err
	}
	return writeOffered(ctx, c, harness, appendOffered(had, said.Models), false)
}

// saveOffered saves what a harness told when it was asked for its models. Only its server's answer
// takes one out. Without that it's the list built into the program, which updates the entries it
// names and adds new ones within the remaining budget without evicting previously saved models.
func saveOffered(ctx context.Context, c *sql.Conn, harness string, told []adapter.Model, server bool) error {
	if server {
		return writeOffered(ctx, c, harness, joined(told, nil), true)
	}
	had, _, err := readOffered(ctx, c, harness)
	if err != nil {
		return err
	}
	return writeOffered(ctx, c, harness, mergeBuiltIn(told, had), false)
}

func modelJSONSize(m adapter.Model) int {
	b, err := json.Marshal(m)
	if err != nil {
		return maxOffered + 1
	}
	return len(b) + 1 // entry plus comma or closing bracket
}

func dedupeModels(first, other []adapter.Model) (list []adapter.Model) {
	seen := make(map[string]bool, len(first)+len(other))
	for _, m := range slices.Concat(first, other) {
		if !seen[m.Value] {
			seen[m.Value] = true
			list = append(list, m)
		}
	}
	return list
}

func shedDescriptions(list []adapter.Model) (total int, sizes []int) {
	if len(list) == 0 {
		return 0, nil
	}
	total, sizes = 1, make([]int, len(list)) // opening bracket
	for i, m := range list {
		sizes[i] = modelJSONSize(m)
		total += sizes[i]
	}
	for i := len(list) - 1; i >= 0 && total > maxOffered; i-- {
		if list[i].Description == "" {
			continue
		}
		list[i].Description = ""
		next := modelJSONSize(list[i])
		total += next - sizes[i]
		sizes[i] = next
	}
	return total, sizes
}

// joined is the first list and after it what only the other one has, bounded to maxOffered.
// When the deduplicated list exceeds maxOffered, descriptions are dropped from the end
// before any model is omitted.
func joined(first, other []adapter.Model) []adapter.Model {
	list := dedupeModels(first, other)
	total, sizes := shedDescriptions(list)
	for len(list) > 0 && total > maxOffered {
		total -= sizes[len(list)-1]
		list = list[:len(list)-1]
	}
	return list
}

// appendOffered appends newly seen agent-reported models to had within maxOffered
// without changing or evicting any previously saved identity in had. If the
// description-free saved list itself still exceeds maxOffered (e.g. a historical
// row migrated by ext_0027_harness_lists.sql), had is kept unchanged.
func appendOffered(had, added []adapter.Model) []adapter.Model {
	if len(had) == 0 {
		return joined(added, nil)
	}
	hadSet := make(map[string]bool, len(had))
	for _, m := range had {
		hadSet[m.Value] = true
	}
	list := dedupeModels(had, added)
	total, sizes := shedDescriptions(list)
	for i := len(list) - 1; i >= 0 && total > maxOffered; i-- {
		if hadSet[list[i].Value] {
			continue
		}
		total -= sizes[i]
		list, sizes = slices.Delete(list, i, i+1), slices.Delete(sizes, i, i+1)
	}
	if total > maxOffered {
		return slices.Clone(had)
	}
	return list
}

// mergeBuiltIn merges a non-server (built-in) list into the previously saved list had.
// Saved identities in had are never evicted for new built-in entries: descriptions are shed
// first, then trailing built-in-only additions are dropped, and bloated updates revert to
// their prior saved entries. If the description-free saved list itself still exceeds
// maxOffered (e.g. a historical row migrated by ext_0027_harness_lists.sql), had is kept
// unchanged so zero previously saved identities are lost.
func mergeBuiltIn(told, had []adapter.Model) []adapter.Model {
	if len(had) == 0 {
		return joined(told, nil)
	}
	hadByVal := make(map[string]adapter.Model, len(had))
	for _, m := range had {
		if _, dup := hadByVal[m.Value]; !dup {
			hadByVal[m.Value] = m
		}
	}
	list := dedupeModels(told, had)
	total, sizes := shedDescriptions(list)
	for i := len(list) - 1; i >= 0 && total > maxOffered; i-- {
		if _, saved := hadByVal[list[i].Value]; saved {
			continue
		}
		total -= sizes[i]
		list, sizes = slices.Delete(list, i, i+1), slices.Delete(sizes, i, i+1)
	}
	for i := len(list) - 1; i >= 0 && total > maxOffered; i-- {
		prev := hadByVal[list[i].Value]
		prev.Description = ""
		if next := modelJSONSize(prev); next < sizes[i] {
			list[i], total, sizes[i] = prev, total+next-sizes[i], next
		}
	}
	if total > maxOffered {
		return slices.Clone(had)
	}
	return list
}

func choiceJSONSize(c hub.ModelChoice) int {
	b, err := json.Marshal(c)
	if err != nil {
		return maxBoxBytes
	}
	return len(b) + 1
}

// fitLegacyModels sheds descriptions and trims trailing entries from v.Models
// when it is not mirrored from an entry in v.ModelsOf.
func fitLegacyModels(v *hub.Box, rawLen int) {
	if len(v.Models) == 0 || rawLen <= maxBoxBytes {
		return
	}
	v.Models = slices.Clone(v.Models)
	sizes := make([]int, len(v.Models))
	for i, c := range v.Models {
		sizes[i] = choiceJSONSize(c)
	}
	excess := rawLen - maxBoxBytes
	for i := len(v.Models) - 1; i >= 0 && excess > 0; i-- {
		if v.Models[i].Description == "" {
			continue
		}
		v.Models[i].Description = ""
		next := choiceJSONSize(v.Models[i])
		excess -= sizes[i] - next
		sizes[i] = next
	}
	raw, err := json.Marshal(*v)
	if err != nil || len(raw) <= maxBoxBytes {
		return
	}
	for excess = len(raw) - maxBoxBytes; len(v.Models) > 0; {
		last := len(v.Models) - 1
		excess -= sizes[last]
		if last == 0 {
			v.Models = nil
		} else {
			v.Models = v.Models[:last]
		}
		sizes = sizes[:last]
		if excess <= 0 {
			if raw, err = json.Marshal(*v); err != nil || len(raw) <= maxBoxBytes {
				return
			}
			excess = len(raw) - maxBoxBytes
		}
	}
}

// fitBoxModels trims model lists (v.ModelsOf and v.Models) so model metadata never
// pushes a serialized hub.Box past maxBoxBytes, shedding descriptions across harnesses
// before trimming selectable entries and keeping v.Models in sync. If non-model box
// fields already exceed maxBoxBytes, all model lists are cleared to nil so models add
// zero bytes of overhead.
func fitBoxModels(v *hub.Box) {
	if len(v.ModelsOf) == 0 && len(v.Models) == 0 {
		return
	}
	raw, err := json.Marshal(*v)
	if err != nil || len(raw) <= maxBoxBytes {
		return
	}
	legacy := ""
	if len(v.Models) > 0 {
		for _, h := range Harnesses() {
			if h.Agents && len(v.ModelsOf[h.Kind]) > 0 {
				legacy = h.Kind
				break
			}
		}
	}
	modelsOf := make(map[string][]hub.ModelChoice, len(v.ModelsOf))
	var kinds, extra []string
	seen := make(map[string]bool, len(v.ModelsOf))
	for _, h := range Harnesses() {
		if list := v.ModelsOf[h.Kind]; len(list) > 0 {
			modelsOf[h.Kind], kinds, seen[h.Kind] = slices.Clone(list), append(kinds, h.Kind), true
		}
	}
	for k, list := range v.ModelsOf {
		if !seen[k] && len(list) > 0 {
			modelsOf[k], extra = slices.Clone(list), append(extra, k)
		}
	}
	slices.Sort(extra)
	kinds = append(kinds, extra...)
	if len(kinds) == 0 {
		v.ModelsOf = nil
		fitLegacyModels(v, len(raw))
		return
	}
	v.ModelsOf = modelsOf
	syncLegacy := func() {
		if legacy != "" {
			v.Models = v.ModelsOf[legacy]
		}
	}
	syncLegacy()

	weight := func(k string) int {
		if k == legacy {
			return 2
		}
		return 1
	}
	sizes, totals, maxLen := make(map[string][]int, len(kinds)), make(map[string]int, len(kinds)), 0
	for _, k := range kinds {
		list := v.ModelsOf[k]
		maxLen = max(maxLen, len(list))
		s := make([]int, len(list))
		for i, c := range list {
			s[i] = choiceJSONSize(c)
			totals[k] += s[i]
		}
		sizes[k] = s
	}

	// Stage 1: shed descriptions round-robin from the tail across harnesses.
	excess := len(raw) - maxBoxBytes
	for idx := maxLen - 1; idx >= 0 && excess > 0; idx-- {
		for j := len(kinds) - 1; j >= 0 && excess > 0; j-- {
			k, list := kinds[j], v.ModelsOf[kinds[j]]
			if idx >= len(list) || list[idx].Description == "" {
				continue
			}
			list[idx].Description = ""
			next := choiceJSONSize(list[idx])
			diff := sizes[k][idx] - next
			sizes[k][idx], totals[k], excess = next, totals[k]-diff, excess-weight(k)*diff
		}
	}
	syncLegacy()
	if raw, err = json.Marshal(*v); err != nil || len(raw) <= maxBoxBytes {
		return
	}

	// Stage 2: trim trailing entries from the largest weighted harness list until within budget.
	for excess = len(raw) - maxBoxBytes; len(v.ModelsOf) > 0; {
		best, bestBytes := "", 0
		for _, k := range kinds {
			if len(v.ModelsOf[k]) > 0 {
				if w := weight(k) * totals[k]; w >= bestBytes {
					best, bestBytes = k, w
				}
			}
		}
		if best == "" {
			break
		}
		list := v.ModelsOf[best]
		last := len(list) - 1
		removed := sizes[best][last]
		totals[best], sizes[best], excess = totals[best]-removed, sizes[best][:last], excess-weight(best)*removed
		if last == 0 {
			delete(v.ModelsOf, best)
		} else {
			v.ModelsOf[best] = list[:last]
		}
		if len(v.ModelsOf) == 0 {
			v.ModelsOf = nil
		}
		syncLegacy()
		if excess <= 0 {
			if raw, err = json.Marshal(*v); err != nil || len(raw) <= maxBoxBytes {
				return
			}
			excess = len(raw) - maxBoxBytes
		}
	}
	if legacy == "" && len(v.Models) > 0 {
		if raw, err = json.Marshal(*v); err == nil && len(raw) > maxBoxBytes {
			fitLegacyModels(v, len(raw))
		}
	}
}

func writeOffered(ctx context.Context, c *sql.Conn, harness string, list []adapter.Model, asked bool) error {
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return changeOne(ctx, c, `INSERT INTO harness_lists(harness,list,asked) VALUES(?,?,?)
		ON CONFLICT DO UPDATE SET list=excluded.list,asked=excluded.asked`, harness, string(b), asked)
}
