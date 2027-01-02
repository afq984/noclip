package boxes

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

const (
	boxesImportPrefix      = "github.com/afq984/noclip/internal/hub/boxes/"
	transcriptImportPrefix = "github.com/afq984/noclip/internal/transcript/"
)

// knownHarnesses are the harness prefixes that classify glue files (<harness>*.go)
// and harness-specific packages under internal/hub/boxes/ and internal/transcript/.
var knownHarnesses = []string{"claude", "codex", "agy", "grok"}

// harnessLiteralNames are the lowercase harness tokens scanned inside non-import
// Go string literals in shared files.
var harnessLiteralNames = []string{"claude", "codex", "agy", "grok", "antigravity"}

// allowedSiblingImports captures the exact pre-existing sibling harness imports
// inside named harness glue files (<harness>*.go). Shrinking ratchet: any new
// sibling import fails, and removing a pre-existing leak fails until its entry
// here is removed.
var allowedSiblingImports = map[string][]string{
	"codexview.go": {boxesImportPrefix + "agy"}, // A2.3b: viewError
}

// allowedSharedImports is the exact shrinking ratchet of temporary harness
// package imports in shared internal/hub/boxes/*.go files. No shared file needs
// a permanent harness import; every entry belongs to a scheduled cleanup slice.
var allowedSharedImports = map[string][]string{
	// A2.3b: history view seam
	"agentresume.go": {boxesImportPrefix + "agy", boxesImportPrefix + "codex"},
	"recall.go":      {boxesImportPrefix + "claude"},
	"viewhooks.go": {
		boxesImportPrefix + "agy",
		boxesImportPrefix + "claude",
		boxesImportPrefix + "codex",
		transcriptImportPrefix + "claude",
		transcriptImportPrefix + "codex",
	},
	"views.go": {boxesImportPrefix + "claude"},

	// A2.5: optional harness capabilities
	"cleared.go":   {boxesImportPrefix + "claude"},
	"elsewhere.go": {boxesImportPrefix + "claude", transcriptImportPrefix + "claude"},
	"moves.go":     {boxesImportPrefix + "claude"},
	"pictures.go":  {boxesImportPrefix + "claude"},
	"subagents.go": {transcriptImportPrefix + "claude"},
	"unheard.go":   {boxesImportPrefix + "claude", transcriptImportPrefix + "claude"},
}

// permanentLiteral identifies an intentional, permanent harness-name literal
// by its enclosing function name ("" for package-level) and exact unquoted
// string value. Matched independently of temporary refactor debt.
type permanentLiteral struct {
	fn    string
	value string
}

// permanentSharedLiterals are intentional, permanent harness-name literals in
// shared files required for host bootstrap, legacy wire JSON or companion tables.
var permanentSharedLiterals = map[string]map[permanentLiteral]int{
	// Council 055 retains the rollback-compatible companion tables in
	// ext_0015, ext_0017 and ext_0022. Pin only these predicates and erase names.
	"agents.go": {
		{fn: "readAgent", value: "claude"}:                                                                         1, // legacy a.Session wire field
		{value: `EXISTS (SELECT 1 FROM agy_questions q WHERE q.box=d.box AND q.job=d.job)`}:                        1,
		{value: `EXISTS (SELECT 1 FROM codex_commands c WHERE c.box=d.box AND c.agent=d.agent AND c.turn=d.turn)`}: 1,
	},
	"send_states.go": {
		{value: `EXISTS (SELECT 1 FROM agy_prompts a WHERE a.box=r.box AND a.hub_id=r.hub_id AND (a.line IS NOT NULL OR a.call=a.answer))`}: 1,
		{value: `EXISTS (SELECT 1 FROM agy_prompts a WHERE a.box=r.box AND a.hub_id=r.hub_id AND a.answer IS NOT NULL)`}:                    1,
	},
	"msgwait.go": {{value: `EXISTS (SELECT 1 FROM agy_prompts p WHERE p.box=r.box AND p.hub_id=r.hub_id)`}: 1},
	"prompts.go": {{value: `SELECT 1 FROM agy_questions q WHERE q.box=h.box AND q.job=h.job`}: 1},
	"records.go": {{fn: "remove", value: "codex_commands"}: 1, {fn: "remove", value: "codex_lists"}: 1},
	"host.go":    {{fn: "RecordHost", value: `["claude"]`}: 1}, // host bootstrap initial harnesses JSON
	"list.go":    {{fn: "view", value: "claude"}: 1},           // legacy v.Models wire field
}

// debtSharedLiterals is the exact shrinking ratchet of temporary harness token
// multiplicities in shared files (excluding permanentSharedLiterals). Every
// harness token occurrence inside each non-import string literal is counted,
// so expanding a single SQL/JSON string with another harness name or swapping
// one harness name for another fails immediately.
var debtSharedLiterals = map[string]map[string]int{
	// A2.3b: history view seam
	"agentresume.go": {"agy": 1, "claude": 1, "codex": 1},

	// A2.5: optional harness capabilities
	"cleared.go":   {"claude": 1},
	"elsewhere.go": {"claude": 3},
	"helper.go":    {"claude": 1},
	"views.go":     {"claude": 1}, // k.past harness literal
	"writer.go":    {"claude": 1},
}

type literalHit struct {
	line   int
	fn     string
	value  string
	tokens []string
}

type scannedFile struct {
	name           string
	owner          string // "" for shared files; harness prefix for glue files
	harnessImports []string
	literals       []literalHit
}

func boxesDir(t *testing.T) string {
	t.Helper()
	if src := os.Getenv("TEST_SRCDIR"); src != "" {
		return filepath.Join(src, os.Getenv("TEST_WORKSPACE"), "internal", "hub", "boxes")
	}
	return "."
}

func harnessOwner(filename string) string {
	for _, h := range knownHarnesses {
		if strings.HasPrefix(filename, h) {
			return h
		}
	}
	return ""
}

func importHarness(imp string) string {
	for _, prefix := range []string{boxesImportPrefix, transcriptImportPrefix} {
		rest, ok := strings.CutPrefix(imp, prefix)
		if !ok {
			continue
		}
		first, _, _ := strings.Cut(rest, "/")
		if slices.Contains(knownHarnesses, first) {
			return first
		}
	}
	return ""
}

// harnessTokens splits s on non-alphanumeric boundaries and returns every
// lowercase harness token occurrence in order. Because splitting never consumes
// delimiters across adjacent tokens, multi-harness strings such as
// "IN ('codex','grok')" or `["claude","grok"]` report every occurrence.
func harnessTokens(s string) []string {
	var out []string
	for _, field := range strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		tok := strings.ToLower(field)
		if slices.Contains(harnessLiteralNames, tok) {
			out = append(out, tok)
		}
	}
	return out
}

func parseBoxesFile(fset *token.FileSet, name, path string, src any) (scannedFile, error) {
	f, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return scannedFile{}, fmt.Errorf("parse %s: %w", path, err)
	}
	sf := scannedFile{name: name, owner: harnessOwner(name)}

	impSet := map[string]bool{}
	for _, spec := range f.Imports {
		imp, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return scannedFile{}, fmt.Errorf("%s: unquote import %s: %w", name, spec.Path.Value, err)
		}
		if importHarness(imp) != "" {
			impSet[imp] = true
		}
	}
	for imp := range impSet {
		sf.harnessImports = append(sf.harnessImports, imp)
	}
	slices.Sort(sf.harnessImports)

	var scanErr error
	var walk func(n ast.Node, fn string)
	walk = func(n ast.Node, fn string) {
		if n == nil || scanErr != nil {
			return
		}
		switch x := n.(type) {
		case *ast.ImportSpec:
			return
		case *ast.FuncDecl:
			if x.Recv != nil {
				walk(x.Recv, x.Name.Name)
			}
			if x.Type != nil {
				walk(x.Type, x.Name.Name)
			}
			if x.Body != nil {
				walk(x.Body, x.Name.Name)
			}
			return
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return
			}
			val, err := strconv.Unquote(x.Value)
			if err != nil {
				scanErr = fmt.Errorf("%s: unquote literal %s: %w", name, x.Value, err)
				return
			}
			if toks := harnessTokens(val); len(toks) > 0 {
				sf.literals = append(sf.literals, literalHit{
					line:   fset.Position(x.Pos()).Line,
					fn:     fn,
					value:  val,
					tokens: toks,
				})
			}
			return
		}
		ast.Inspect(n, func(child ast.Node) bool {
			if child == nil || child == n {
				return true
			}
			walk(child, fn)
			return false
		})
	}
	walk(f, "")
	if scanErr != nil {
		return scannedFile{}, scanErr
	}
	return sf, nil
}

func scanBoxesProdFiles(t *testing.T) []scannedFile {
	t.Helper()
	dir := boxesDir(t)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	if !slices.Contains(names, "codecs.go") || !slices.Contains(names, "harnesses.go") {
		t.Fatalf("production sources missing from %s (found %d files); check BUILD.bazel test data", dir, len(names))
	}

	fset := token.NewFileSet()
	out := make([]scannedFile, 0, len(names))
	for _, name := range names {
		sf, err := parseBoxesFile(fset, name, filepath.Join(dir, name), nil)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, sf)
	}
	return out
}

func checkSiblingImports(files []scannedFile, allowed map[string][]string) []string {
	var errs []string
	seenGlue := map[string]bool{}
	for _, f := range files {
		if f.owner == "" {
			continue
		}
		seenGlue[f.name] = true
		var siblings []string
		for _, imp := range f.harnessImports {
			if importHarness(imp) != f.owner {
				siblings = append(siblings, imp)
			}
		}
		want := slices.Clone(allowed[f.name])
		slices.Sort(want)
		if !slices.Equal(siblings, want) {
			errs = append(errs, fmt.Sprintf("%s (owner %q): sibling harness imports = %v, want %v (shrink allowedSiblingImports when fixed; never add new sibling leaks)",
				f.name, f.owner, siblings, want))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(allowed)) {
		if !seenGlue[name] {
			errs = append(errs, fmt.Sprintf("allowedSiblingImports lists %q which is not a named harness glue file", name))
		}
		if len(allowed[name]) == 0 {
			errs = append(errs, fmt.Sprintf("allowedSiblingImports[%q] is empty; remove stale entry", name))
		}
	}
	return errs
}

func checkSharedImports(files []scannedFile, allowed map[string][]string) []string {
	var errs []string
	seenShared := map[string]bool{}
	for _, f := range files {
		if f.owner != "" {
			continue
		}
		seenShared[f.name] = true
		want := slices.Clone(allowed[f.name])
		slices.Sort(want)
		if !slices.Equal(f.harnessImports, want) {
			errs = append(errs, fmt.Sprintf("%s: harness imports = %v, want %v (shrink allowedSharedImports when cleaned; never add new harness imports to shared files)",
				f.name, f.harnessImports, want))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(allowed)) {
		if !seenShared[name] {
			errs = append(errs, fmt.Sprintf("allowedSharedImports lists %q which is not a shared production file", name))
		}
		if len(allowed[name]) == 0 {
			errs = append(errs, fmt.Sprintf("allowedSharedImports[%q] is empty; remove stale entry", name))
		}
	}
	return errs
}

func formatTokenCounts(m map[string]int) string {
	if len(m) == 0 {
		return "{}"
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		parts = append(parts, fmt.Sprintf("%s:%d", k, m[k]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

func checkSharedLiterals(files []scannedFile, permanent map[string]map[permanentLiteral]int, debt map[string]map[string]int) []string {
	var errs []string
	seenShared := map[string]bool{}
	for _, f := range files {
		if f.owner != "" {
			continue
		}
		seenShared[f.name] = true

		needPerm := maps.Clone(permanent[f.name])
		debtGot := map[string]int{}
		var debtHits []string
		for _, h := range f.literals {
			key := permanentLiteral{fn: h.fn, value: h.value}
			if needPerm[key] > 0 {
				needPerm[key]--
				continue
			}
			for _, tok := range h.tokens {
				debtGot[tok]++
			}
			pv := strings.ReplaceAll(h.value, "\n", `\n`)
			if len(pv) > 80 {
				pv = pv[:80] + "..."
			}
			debtHits = append(debtHits, fmt.Sprintf("L%d(%s):%q->%v", h.line, h.fn, pv, h.tokens))
		}

		for perm, rem := range needPerm {
			if rem > 0 {
				errs = append(errs, fmt.Sprintf("%s: missing %d permanent compatibility literal %q in func %q (update permanentSharedLiterals if intentionally removed)",
					f.name, rem, perm.value, perm.fn))
			}
		}

		wantDebt := debt[f.name]
		if !maps.Equal(debtGot, wantDebt) {
			errs = append(errs, fmt.Sprintf("%s: debt harness tokens = %s, want %s (hits: [%s])",
				f.name, formatTokenCounts(debtGot), formatTokenCounts(wantDebt), strings.Join(debtHits, ", ")))
		}
	}

	for _, name := range slices.Sorted(maps.Keys(permanent)) {
		if !seenShared[name] {
			errs = append(errs, fmt.Sprintf("permanentSharedLiterals lists %q which is not a shared production file", name))
		}
		if len(permanent[name]) == 0 {
			errs = append(errs, fmt.Sprintf("permanentSharedLiterals[%q] is empty; remove stale entry", name))
		}
		for perm, n := range permanent[name] {
			if n <= 0 {
				errs = append(errs, fmt.Sprintf("permanentSharedLiterals[%q][%q in %q] = %d; remove non-positive entry", name, perm.value, perm.fn, n))
			}
			if len(harnessTokens(perm.value)) == 0 {
				errs = append(errs, fmt.Sprintf("permanentSharedLiterals[%q][%q] contains no harness token", name, perm.value))
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(debt)) {
		if !seenShared[name] {
			errs = append(errs, fmt.Sprintf("debtSharedLiterals lists %q which is not a shared production file", name))
		}
		if len(debt[name]) == 0 {
			errs = append(errs, fmt.Sprintf("debtSharedLiterals[%q] is empty; remove stale entry", name))
		}
		for tok, n := range debt[name] {
			if !slices.Contains(harnessLiteralNames, tok) {
				errs = append(errs, fmt.Sprintf("debtSharedLiterals[%q] has unknown harness token %q", name, tok))
			}
			if n <= 0 {
				errs = append(errs, fmt.Sprintf("debtSharedLiterals[%q][%q] = %d; remove non-positive entry", name, tok, n))
			}
		}
	}
	return errs
}

func TestHarnessGlueSiblingImports(t *testing.T) {
	for _, err := range checkSiblingImports(scanBoxesProdFiles(t), allowedSiblingImports) {
		t.Error(err)
	}
}

func TestSharedFilesNoNewHarnessImports(t *testing.T) {
	for _, err := range checkSharedImports(scanBoxesProdFiles(t), allowedSharedImports) {
		t.Error(err)
	}
}

func TestSharedFilesNoNewHarnessLiterals(t *testing.T) {
	for _, err := range checkSharedLiterals(scanBoxesProdFiles(t), permanentSharedLiterals, debtSharedLiterals) {
		t.Error(err)
	}
}

func TestHarnessLiteralTokens(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"claude", []string{"claude"}},
		{"codex", []string{"codex"}},
		{"agy", []string{"agy"}},
		{"grok", []string{"grok"}},
		{"Antigravity", []string{"antigravity"}},
		{`s.harness='codex'`, []string{"codex"}},
		{`d.harness NOT IN ('codex','grok')`, []string{"codex", "grok"}},
		{`IN ('claude','codex','agy')`, []string{"claude", "codex", "agy"}},
		{`["claude","grok"]`, []string{"claude", "grok"}},
		{`SELECT 1 FROM agy_prompts JOIN codex_lists`, []string{"agy", "codex"}},
		{`.grok/auth.json`, []string{"grok"}},
		{`AGY_CLI_DISABLE_AUTO_UPDATE=true`, []string{"agy"}},
		{"claude_codex-agy/grok", []string{"claude", "codex", "agy", "grok"}},
		{"", nil},
		{"plain text", nil},
		{"pedagogy", nil},
		{"demagogy", nil},
		{"grokking", nil},
		{"strategy", nil},
		{"agents", nil},
		{"agent_starts", nil},
	} {
		if got := harnessTokens(tc.in); !slices.Equal(got, tc.want) {
			t.Errorf("harnessTokens(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestRatchetGuardMutations(t *testing.T) {
	parse := func(t *testing.T, name, src string) scannedFile {
		t.Helper()
		sf, err := parseBoxesFile(token.NewFileSet(), name, name, src)
		if err != nil {
			t.Fatal(err)
		}
		return sf
	}

	t.Run("multi-harness SQL expansion in allowlisted string", func(t *testing.T) {
		base := parse(t, "agents.go", `package boxes
const keptThread = "(d.harness NOT IN ('codex','grok'))"
func readAgent(harness string) { if harness == "claude" {} }
`)
		perm := map[string]map[permanentLiteral]int{"agents.go": {{fn: "readAgent", value: "claude"}: 1}}
		debt := map[string]map[string]int{"agents.go": {"codex": 1}}
		errs := checkSharedLiterals([]scannedFile{base}, perm, debt)
		if len(errs) == 0 || !strings.Contains(errs[0], "grok:1") {
			t.Fatalf("expected grok token failure, got %v", errs)
		}
	})

	t.Run("companion predicate expanded with another table", func(t *testing.T) {
		f := parse(t, "prompts.go", `package boxes
const heldQuestion = "SELECT 1 FROM agy_questions q JOIN grok_questions USING(box,job) WHERE q.box=h.box AND q.job=h.job"
`)
		perm := map[string]map[permanentLiteral]int{"prompts.go": permanentSharedLiterals["prompts.go"]}
		joined := strings.Join(checkSharedLiterals([]scannedFile{f}, perm, nil), "\n")
		if !strings.Contains(joined, "missing 1 permanent compatibility literal") || !strings.Contains(joined, "grok:1") {
			t.Fatalf("expected companion predicate mismatch and new harness failure, got %s", joined)
		}
	})

	t.Run("permanent bootstrap JSON expanded with another harness", func(t *testing.T) {
		f := parse(t, "host.go", "package boxes\nfunc RecordHost() { const harnesses = `[\"claude\",\"grok\"]`; _ = harnesses }\n")
		perm := map[string]map[permanentLiteral]int{"host.go": {{fn: "RecordHost", value: `["claude"]`}: 1}}
		errs := checkSharedLiterals([]scannedFile{f}, perm, nil)
		joined := strings.Join(errs, "\n")
		if !strings.Contains(joined, "missing 1 permanent compatibility literal") || !strings.Contains(joined, "grok:1") {
			t.Fatalf("expected permanent mismatch + grok debt failure, got %v", errs)
		}
	})

	t.Run("harness literal swapped in debt file", func(t *testing.T) {
		f := parse(t, "helper.go", `package boxes
func runHelper() string { return "grok" }
`)
		debt := map[string]map[string]int{"helper.go": {"claude": 1}}
		errs := checkSharedLiterals([]scannedFile{f}, nil, debt)
		if len(errs) == 0 || !strings.Contains(errs[0], "{grok:1}") || !strings.Contains(errs[0], "want {claude:1}") {
			t.Fatalf("expected claude->grok swap failure, got %v", errs)
		}
	})

	t.Run("permanent literal swapped for debt literal in same file", func(t *testing.T) {
		f := parse(t, "agents.go", `package boxes
const extra = "s.harness='claude'"
func readAgent() {}
`)
		perm := map[string]map[permanentLiteral]int{"agents.go": {{fn: "readAgent", value: "claude"}: 1}}
		errs := checkSharedLiterals([]scannedFile{f}, perm, nil)
		joined := strings.Join(errs, "\n")
		if !strings.Contains(joined, "missing 1 permanent compatibility literal") || !strings.Contains(joined, "debt harness tokens = {claude:1}") {
			t.Fatalf("expected both permanent-missing and debt-unexpected errors, got %v", errs)
		}
	})

	t.Run("permanent literal moved to another function", func(t *testing.T) {
		f := parse(t, "agents.go", `package boxes
func other() string { return "claude" }
func readAgent() {}
`)
		perm := map[string]map[permanentLiteral]int{"agents.go": {{fn: "readAgent", value: "claude"}: 1}}
		errs := checkSharedLiterals([]scannedFile{f}, perm, nil)
		joined := strings.Join(errs, "\n")
		if !strings.Contains(joined, "missing 1 permanent compatibility literal") || !strings.Contains(joined, "debt harness tokens = {claude:1}") {
			t.Fatalf("expected enclosing-func mismatch failure, got %v", errs)
		}
	})

	t.Run("clean shared file adding literal or import", func(t *testing.T) {
		litFile := parse(t, "pick.go", `package boxes
var x = "claude"
`)
		if errs := checkSharedLiterals([]scannedFile{litFile}, nil, nil); len(errs) == 0 {
			t.Fatal("expected clean-file literal failure")
		}
		impFile := parse(t, "codecs.go", `package boxes
import _ "github.com/afq984/noclip/internal/hub/boxes/claude"
`)
		if errs := checkSharedImports([]scannedFile{impFile}, nil); len(errs) == 0 {
			t.Fatal("expected clean-file import failure")
		}
	})

	t.Run("stale debt and sibling allowlist entries fail ratchet", func(t *testing.T) {
		clean := parse(t, "helper.go", `package boxes
func runHelper() {}
`)
		if errs := checkSharedLiterals([]scannedFile{clean}, nil, map[string]map[string]int{"helper.go": {"claude": 1}}); len(errs) == 0 {
			t.Fatal("expected stale debt literal failure")
		}
		glue := parse(t, "agy.go", `package boxes
import _ "github.com/afq984/noclip/internal/hub/boxes/claude"
`)
		if errs := checkSiblingImports([]scannedFile{glue}, nil); len(errs) == 0 {
			t.Fatal("expected forbidden sibling import failure")
		}
		cleanGlue := parse(t, "codex.go", `package boxes
import _ "github.com/afq984/noclip/internal/hub/boxes/codex"
`)
		if errs := checkSiblingImports([]scannedFile{cleanGlue}, map[string][]string{"codex.go": {boxesImportPrefix + "claude"}}); len(errs) == 0 {
			t.Fatal("expected stale sibling allowlist failure")
		}
	})
}
