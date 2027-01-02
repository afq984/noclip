package boxes

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/afq984/noclip/internal/box/harness"
	"github.com/afq984/noclip/internal/box/launch"
	"github.com/afq984/noclip/internal/hub/boxes/agy"
	"github.com/afq984/noclip/internal/hub/boxes/agy/agytest"
	"github.com/afq984/noclip/internal/hub/boxes/claude"
	"github.com/afq984/noclip/internal/hub/boxes/codex"
	"github.com/afq984/noclip/internal/hub/boxes/folder"
	"github.com/afq984/noclip/internal/hub/boxes/ops"
	"github.com/afq984/noclip/internal/hub/history"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/testbin"
)

// TestHarnessRegistryParity verifies that harness IDs stay in sync across
// internal/box/harness.Table, internal/hub/boxes (Harnesses, codecs, records,
// hostHarnesses, inRuns, model-asking), internal/hub/history, and the built
// cmd/noclip-ops binary.
func TestHarnessRegistryParity(t *testing.T) {
	var tableIDs []string
	seen := map[string]bool{}
	for _, e := range harness.Table {
		if e.Name == "" || seen[e.Name] {
			t.Fatalf("harness.Table has invalid or duplicate name %q", e.Name)
		}
		seen[e.Name] = true
		tableIDs = append(tableIDs, e.Name)
	}
	slices.Sort(tableIDs)

	t.Run("boxes", func(t *testing.T) {
		listed := Harnesses()
		var harnessIDs []string
		var modelIDs []string
		var wantHost []string
		for _, h := range listed {
			harnessIDs = append(harnessIDs, h.Kind)
			if h.Models {
				modelIDs = append(modelIDs, h.Kind)
			}
			if h.allows(launch.HostID) {
				wantHost = append(wantHost, h.Kind)
			}
		}
		slices.Sort(harnessIDs)
		if !slices.Equal(harnessIDs, tableIDs) {
			t.Errorf("Harnesses() kinds = %v, want %v (harness.Table)", harnessIDs, tableIDs)
		}

		codecIDs := slices.Sorted(maps.Keys(codecs))
		if !slices.Equal(codecIDs, tableIDs) {
			t.Errorf("codecs keys = %v, want %v (harness.Table)", codecIDs, tableIDs)
		}
		for _, id := range tableIDs {
			c := codecs[id]
			if c.line == "" || c.payload == 0 || c.decode == nil || c.suspends == nil || c.stderr == nil ||
				c.doing == nil || c.view == nil || c.launch == nil || c.dispatch == nil || c.refuse == nil || len(c.modes) == 0 {
				t.Errorf("codecs[%q] is missing required fields", id)
			}
			if unknownHarness(id) {
				t.Errorf("unknownHarness(%q) = true, want false", id)
			}
			if !runs(id) {
				t.Errorf("runs(%q) = false, want true", id)
			}
		}
		for _, bad := range []string{"", "unknown"} {
			if !unknownHarness(bad) {
				t.Errorf("unknownHarness(%q) = false, want true", bad)
			}
			if runs(bad) {
				t.Errorf("runs(%q) = true, want false", bad)
			}
		}

		gotHost := hostHarnesses()
		slices.Sort(gotHost)
		slices.Sort(wantHost)
		if !slices.Equal(gotHost, wantHost) {
			t.Errorf("hostHarnesses() = %v, want %v", gotHost, wantHost)
		}
		for _, id := range gotHost {
			if !seen[id] {
				t.Errorf("hostHarnesses() includes %q, absent from harness.Table", id)
			}
		}

		// Verify SQL inRuns matches harness.Table exactly (both membership and parsed literal list).
		db, err := store.Open(filepath.Join(t.TempDir(), "state"))
		check(t, err)
		t.Cleanup(func() { db.Close() })
		for _, id := range tableIDs {
			var ok bool
			check(t, db.DB.QueryRow("SELECT ? "+inRuns, id).Scan(&ok))
			if !ok {
				t.Errorf("SQL %s rejected %q", inRuns, id)
			}
		}
		var badOK bool
		check(t, db.DB.QueryRow("SELECT ? "+inRuns, "unknown").Scan(&badOK))
		if badOK {
			t.Errorf("SQL %s accepted unknown harness", inRuns)
		}
		body, ok := strings.CutPrefix(inRuns, "IN (")
		body, ok2 := strings.CutSuffix(body, ")")
		if !ok || !ok2 {
			t.Fatalf("unexpected inRuns form %q", inRuns)
		}
		var sqlIDs []string
		for part := range strings.SplitSeq(body, ",") {
			sqlIDs = append(sqlIDs, strings.Trim(strings.TrimSpace(part), "'"))
		}
		slices.Sort(sqlIDs)
		if !slices.Equal(sqlIDs, tableIDs) {
			t.Errorf("inRuns literals = %v, want %v", sqlIDs, tableIDs)
		}
		if !strings.Contains(HostConversations, "d.harness "+inRuns) {
			t.Errorf("HostConversations does not derive harness filter from inRuns: %q", HostConversations)
		}

		// Verify inInitOnAdmission matches codec.initOnAdmission in SQL.
		var wantInit []string
		for _, id := range tableIDs {
			var got bool
			check(t, db.DB.QueryRow("SELECT ? "+inInitOnAdmission, id).Scan(&got))
			if got != codecs[id].initOnAdmission {
				t.Errorf("SQL %s for %q = %v, want %v", inInitOnAdmission, id, got, codecs[id].initOnAdmission)
			}
			if codecs[id].initOnAdmission {
				wantInit = append(wantInit, id)
			}
		}
		var badInit bool
		check(t, db.DB.QueryRow("SELECT ? "+inInitOnAdmission, "unknown").Scan(&badInit))
		if badInit {
			t.Errorf("SQL %s accepted unknown harness", inInitOnAdmission)
		}
		if !slices.Equal(wantInit, []string{harness.ClaudeCode}) {
			t.Errorf("initOnAdmission harnesses = %v, want [%s]", wantInit, harness.ClaudeCode)
		}

		// Verify capability flags and unified codec metadata.
		wantInheritsEffort := map[string]bool{
			harness.ClaudeCode:  false,
			harness.Codex:       true,
			harness.Antigravity: true,
		}
		for _, id := range tableIDs {
			c := codecs[id]
			if c.harness.Kind != id {
				t.Errorf("codecs[%q].harness.Kind = %q", id, c.harness.Kind)
			}
			wantClaude := id == harness.ClaudeCode
			if c.needsSessionScan != wantClaude || c.legacyStartRow != wantClaude || c.initOnAdmission != wantClaude {
				t.Errorf("codecs[%q] claude-legacy flags = (scan:%v legacyRow:%v init:%v), want all %v",
					id, c.needsSessionScan, c.legacyStartRow, c.initOnAdmission, wantClaude)
			}
			wantInherit, listed := wantInheritsEffort[id]
			if !listed {
				t.Errorf("codecs[%q] missing explicit inheritsEffort expectation in parity table", id)
			} else if c.inheritsEffort != wantInherit {
				t.Errorf("codecs[%q].inheritsEffort = %v, want %v", id, c.inheritsEffort, wantInherit)
			}
			if (c.validModel != nil) != (id == harness.Antigravity) {
				t.Errorf("codecs[%q].validModel set = %v, want %v", id, c.validModel != nil, id == harness.Antigravity)
			}
			if id == harness.Codex {
				if c.commands == nil || len(c.commands()) == 0 {
					t.Errorf("codecs[%q].commands returned no built-in commands", id)
				}
			}
		}

		for _, good := range []string{"claude", "codex", "agy", "grok", "a1-b2"} {
			if !validHarnessKind(good) {
				t.Errorf("validHarnessKind(%q) = false, want true", good)
			}
		}
		for _, bad := range []string{"", "Claude", "1abc", "-abc", "a_b", "a b", "a'b", "a\x00b"} {
			if validHarnessKind(bad) {
				t.Errorf("validHarnessKind(%q) = true, want false", bad)
			}
		}

		for _, good := range []string{"agent_commands", "codex_lists", "a1_b2", "order"} {
			if !validSQLTable(good) {
				t.Errorf("validSQLTable(%q) = false, want true", good)
			}
		}
		for _, bad := range []string{"", "Codex_lists", "1abc", "_abc", "a-b", "a b", "a;DROP", "a\x00b"} {
			if validSQLTable(bad) {
				t.Errorf("validSQLTable(%q) = true, want false", bad)
			}
		}
		if !strings.Contains(agentCommandsQuery, `CASE d.harness WHEN 'codex' THEN x0.list END`) ||
			!strings.Contains(agentCommandsQuery, `LEFT JOIN "codex_lists" x0`) {
			t.Errorf("agentCommandsQuery missing harness-scoped quoted codex_lists join: %q", agentCommandsQuery)
		}

		// Verify loginPlaces derives harness folders from harness.Table in exact order.
		wantPlaces := []string{".ssh", ".aws", ".config/gh", ".claude", ".codex", ".gemini"}
		if got := loginPlaces(); !slices.Equal(got, wantPlaces) {
			t.Errorf("loginPlaces() = %v, want %v", got, wantPlaces)
		}
		wasTable := harness.Table
		t.Cleanup(func() { harness.Table = wasTable })
		harness.Table = append(slices.Clone(wasTable),
			harness.Entry{Name: "sample", Command: ".local/bin/sample", LoginFiles: []string{".sample/auth.json"}},
			harness.Entry{Name: "xdgtool", Command: ".local/bin/xdgtool", LoginFiles: []string{".config/xdgtool/token.json"}},
		)
		wantExtended := append(slices.Clone(wantPlaces), ".sample", ".config/xdgtool")
		if got := loginPlaces(); !slices.Equal(got, wantExtended) {
			t.Errorf("extended loginPlaces() = %v, want %v", got, wantExtended)
		}
		harness.Table = wasTable

		wantAskModels := map[string]bool{
			harness.ClaudeCode:  true,
			harness.Codex:       true,
			harness.Antigravity: true,
		}
		for _, id := range tableIDs {
			c := codecs[id]
			if c.askModels != nil && !c.harness.Models {
				t.Errorf("codecs[%q] defines askModels but harness.Models is false", id)
			}
			wantAsk, listed := wantAskModels[id]
			if !listed {
				t.Errorf("codecs[%q] missing explicit askModels expectation in parity table", id)
			} else if (c.askModels != nil) != wantAsk {
				t.Errorf("codecs[%q].askModels != nil is %v, want %v", id, c.askModels != nil, wantAsk)
			}
		}
	})

	t.Run("history", func(t *testing.T) {
		home := t.TempDir()
		claudePath := filepath.Join(home, ".claude", "projects", "-w", "11111111-1111-4111-8111-111111111111.jsonl")
		check(t, os.MkdirAll(filepath.Dir(claudePath), 0o700))
		check(t, os.WriteFile(claudePath, []byte(`{"type":"user","cwd":"/w","message":{"role":"user","content":"Hello Claude"}}`+"\n"), 0o600))

		codexPath := filepath.Join(home, ".codex", "sessions", "2026", "12", "24", "rollout-2026-12-24T10-00-00-22222222-2222-4222-8222-222222222222.jsonl")
		check(t, os.MkdirAll(filepath.Dir(codexPath), 0o700))
		check(t, os.WriteFile(codexPath, []byte(
			`{"type":"session_meta","payload":{"cwd":"/w"}}`+"\n"+
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Hello Codex"}]}}`+"\n"), 0o600))

		const agySession = "33333333-3333-4333-8333-333333333333"
		ag := agytest.New(t, home, agySession, "/w")
		ag.Asks("Hello Agy")
		ag.Close()

		c := history.New(home)
		found := map[string]bool{}
		for _, s := range c.Sessions() {
			if !seen[s.Kind] {
				t.Errorf("history.Sessions returned unknown kind %q", s.Kind)
			}
			if h, ok := c.Head(s); ok && h.Title != "" {
				found[s.Kind] = true
			}
		}
		historyIDs := slices.Sorted(maps.Keys(found))
		if !slices.Equal(historyIDs, tableIDs) {
			t.Errorf("history discovered kinds = %v, want %v (harness.Table)", historyIDs, tableIDs)
		}
	})

	t.Run("noclip-ops", func(t *testing.T) {
		harnessOps := map[string][]ops.Served{
			harness.Antigravity: agy.Ops,
			harness.ClaudeCode:  claude.Ops,
			harness.Codex:       codex.Ops,
		}
		// Independent inventory of operations expected in each package's Ops slice and
		// served by cmd/noclip-ops, including unexported history/copy ops.
		wantOps := map[string][]string{
			"folder":            {"folder.list"},
			harness.Antigravity: {"agy.copy", "agy.end", "agy.filed", "agy.loggedOut", "agy.recent"},
			harness.ClaudeCode:  {"claude.range"},
			harness.Codex:       {"codex.earlier", "codex.filed", "codex.installed", "codex.loggedOut", "codex.project", "codex.since", "codex.took", "codex.withoutSuggest"},
		}
		// Every exported ops.Func invoked directly by hub callers must be listed above
		// and registered in its package's Ops slice.
		hubCalled := map[string][]string{
			"folder":            {folder.List.Name},
			harness.Antigravity: {agy.LoggedOut.Name, agy.Filed.Name, agy.Recent.Name},
			harness.Codex:       {codex.Project.Name, codex.LoggedOut.Name, codex.Installed.Name, codex.WithoutSuggest.Name, codex.Took.Name, codex.Filed.Name},
		}

		for kind, list := range harnessOps {
			if !seen[kind] {
				t.Errorf("harnessOps includes %q, absent from harness.Table", kind)
			}
			if len(list) == 0 {
				t.Errorf("harnessOps[%q] is empty", kind)
			}
		}
		for kind, c := range codecs {
			if c.view == nil || c.view.newView == nil || (c.view.find == nil && !c.view.fileFirst) || c.view.frame == nil || c.view.hasRecord == nil || c.view.last == nil {
				t.Errorf("codec %q has incomplete view hooks: %+v", kind, c.view)
			}
			usesOps := c.loginRefused != nil || (c.view != nil && (c.view.bind || c.view.hasRecord != nil || c.view.last != nil))
			if usesOps && len(harnessOps[kind]) == 0 {
				t.Errorf("codec %q uses ops.Place but has no registered Ops slice in parity table", kind)
			}
		}

		registered := map[string][]ops.Served{"folder": folder.Ops}
		maps.Copy(registered, harnessOps)

		expected := map[string]string{} // op name -> owner
		for _, owner := range slices.Sorted(maps.Keys(wantOps)) {
			got := ops.Names(registered[owner])
			slices.Sort(got)
			want := slices.Clone(wantOps[owner])
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%s.Ops names = %v, want %v", owner, got, want)
			}
			for _, name := range hubCalled[owner] {
				if !slices.Contains(got, name) {
					t.Errorf("hub-called op %q is missing from %s.Ops (%v)", name, owner, got)
				}
			}
			for _, name := range want {
				if name == "" {
					t.Errorf("%s has an op with empty name", owner)
					continue
				}
				if !strings.HasPrefix(name, owner+".") {
					t.Errorf("%s op %q does not start with %q", owner, name, owner+".")
				}
				if prev, dup := expected[name]; dup {
					t.Errorf("duplicate op name %q in %s and %s", name, prev, owner)
				}
				expected[name] = owner
			}
		}
		for owner := range registered {
			if _, ok := wantOps[owner]; !ok {
				t.Errorf("registered ops owner %q is missing from wantOps inventory", owner)
			}
		}

		bin := testbin.RequireBinary(t, "NOCLIP_OPS_BIN")
		home := t.TempDir()
		probe := func(name string) string {
			t.Helper()
			req, err := json.Marshal(struct {
				Name, Home string
				Q          int
			}{name, home, 0})
			check(t, err)
			cmd := exec.CommandContext(t.Context(), bin)
			cmd.Stdin = bytes.NewReader(append(req, '\n'))
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("noclip-ops %q exited with %v: %s", name, err, out)
			}
			var got struct{ Failed string }
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("noclip-ops %q bad JSON %q: %v", name, out, err)
			}
			return got.Failed
		}

		const unknownReply = "not one of this program's"
		if got := probe("parity.unregistered"); got != unknownReply {
			t.Fatalf("noclip-ops probe for unregistered op returned Failed=%q, want %q", got, unknownReply)
		}
		for _, name := range slices.Sorted(maps.Keys(expected)) {
			if got := probe(name); got == unknownReply {
				t.Errorf("noclip-ops binary does not serve %q (from %s)", name, expected[name])
			}
		}
	})
}

func TestRegisterDeliveryHooks(t *testing.T) {
	for name, omit := range map[string]func(*codec){
		"endedTurns":  func(c *codec) { c.endedTurns = nil },
		"rehold":      func(c *codec) { c.rehold = nil },
		"settleSteer": func(c *codec) { c.settleSteer = nil },
	} {
		t.Run(name, func(t *testing.T) {
			h := codexCodec()
			omit(&h)
			defer func() {
				if recover() == nil {
					t.Error("accepted incomplete delivery hooks")
				}
			}()
			register(h)
		})
	}
}
