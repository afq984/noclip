package boxes

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	boxesImportPrefix      = "github.com/afq984/noclip/internal/hub/boxes/"
	transcriptImportPrefix = "github.com/afq984/noclip/internal/transcript/"
)

// knownHarnesses are the harness prefixes that classify glue files (<harness>*.go)
// and harness-specific packages under internal/hub/boxes/ and internal/transcript/.
var knownHarnesses = []string{"claude", "codex", "agy", "grok"}

// harnessLiteralRE matches standalone harness names ("claude", "codex", "agy",
// "grok", "antigravity") as well as embedded SQL literals ('codex'), SQL table
// names (agy_prompts, codex_lists), dot-paths (.claude.json), JSON arrays
// (["claude"]), and harness env vars (AGY_CLI_...), while avoiding false
// positives on unrelated words containing these substrings (e.g. "pedagogy").
var harnessLiteralRE = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(claude|codex|agy|grok|antigravity)(?:$|[^a-z0-9])`)

// allowedSiblingImports captures the exact pre-existing sibling harness imports
// inside named harness glue files (<harness>*.go). Shrinking ratchet: any new
// sibling import fails, and removing a pre-existing leak fails until its entry
// here is removed.
var allowedSiblingImports = map[string][]string{
	"codex.go":     {boxesImportPrefix + "claude"}, // A3.1: heldLine
	"codexview.go": {boxesImportPrefix + "agy"},    // A2.3b: viewError
}

// allowedSharedImports is the exact shrinking ratchet of temporary harness
// package imports in shared internal/hub/boxes/*.go files. No shared file needs
// a permanent harness import; every entry belongs to a scheduled cleanup slice.
var allowedSharedImports = map[string][]string{
	// A2.2: discovery seam
	"asking.go":   {boxesImportPrefix + "agy", boxesImportPrefix + "claude", boxesImportPrefix + "codex"},
	"commands.go": {boxesImportPrefix + "codex"},

	// A2.3b: history view seam
	"agentresume.go": {boxesImportPrefix + "agy", boxesImportPrefix + "claude", boxesImportPrefix + "codex"},
	"recall.go":      {boxesImportPrefix + "claude"},
	"viewhooks.go": {
		boxesImportPrefix + "agy",
		boxesImportPrefix + "claude",
		boxesImportPrefix + "codex",
		transcriptImportPrefix + "claude",
		transcriptImportPrefix + "codex",
	},
	"views.go": {boxesImportPrefix + "claude"},

	// A2.4: controls seam
	"answers.go":    {boxesImportPrefix + "claude"},
	"interrupts.go": {boxesImportPrefix + "agy"},
	"models.go":     {boxesImportPrefix + "claude"},
	"questions.go":  {boxesImportPrefix + "claude"},
	"sends.go":      {boxesImportPrefix + "claude"},

	// A3.1: driver delivery hooks
	"inputs.go":  {boxesImportPrefix + "agy", boxesImportPrefix + "codex"},
	"live.go":    {boxesImportPrefix + "claude"},
	"prompts.go": {boxesImportPrefix + "claude"},

	// A3.2: adapter-owned SQL boundary
	"send_states.go": {boxesImportPrefix + "agy"},

	// A2.5: optional harness capabilities
	"cleared.go":   {boxesImportPrefix + "claude"},
	"elsewhere.go": {boxesImportPrefix + "claude", transcriptImportPrefix + "claude"},
	"moves.go":     {boxesImportPrefix + "claude"},
	"pictures.go":  {boxesImportPrefix + "claude"},
	"subagents.go": {transcriptImportPrefix + "claude"},
	"unheard.go":   {boxesImportPrefix + "claude", transcriptImportPrefix + "claude"},
}

// permanentSharedLiterals are intentional, permanent harness-name string
// literals in shared files required for host bootstrap or legacy wire JSON
// compatibility. Values are exact matching literal counts.
var permanentSharedLiterals = map[string]int{
	"agents.go": 1, // legacy a.Session wire field
	"host.go":   1, // host bootstrap initial harnesses JSON
	"list.go":   1, // legacy v.Models wire field
}

// debtSharedLiterals is the exact shrinking ratchet of temporary harness-name
// string literals in shared files (in addition to permanentSharedLiterals).
// Adding a literal fails; cleaning one fails until its count here is lowered or
// its entry is removed.
var debtSharedLiterals = map[string]int{
	// A2.2: discovery seam
	"asking.go":   6,
	"commands.go": 7,

	// A2.3b: history view seam
	"agentresume.go": 3,

	// A2.4: controls seam
	"models.go": 1,

	// A3.1: driver delivery hooks
	"inputs.go":  2,
	"live.go":    2,
	"prompts.go": 3,

	// A3.2: adapter-owned SQL boundary
	"agents.go":      4, // turnOpened, keptThread, agy_questions, codex_commands
	"records.go":     2, // codex_commands, codex_lists cleanup
	"send_states.go": 2, // agy_prompts

	// A2.5: optional harness capabilities
	"cleared.go":   1,
	"elsewhere.go": 3,
	"helper.go":    1,
	"views.go":     1, // k.past harness literal
	"writer.go":    1,
}

type literalHit struct {
	line    int
	preview string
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
		path := filepath.Join(dir, name)
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		sf := scannedFile{name: name, owner: harnessOwner(name)}

		impSet := map[string]bool{}
		for _, spec := range f.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("%s: unquote import %s: %v", name, spec.Path.Value, err)
			}
			if importHarness(imp) != "" {
				impSet[imp] = true
			}
		}
		for imp := range impSet {
			sf.harnessImports = append(sf.harnessImports, imp)
		}
		slices.Sort(sf.harnessImports)

		ast.Inspect(f, func(n ast.Node) bool {
			if _, isImport := n.(*ast.ImportSpec); isImport {
				return false
			}
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("%s: unquote literal %s: %v", name, lit.Value, err)
			}
			if harnessLiteralRE.MatchString(val) {
				pv := strings.ReplaceAll(val, "\n", `\n`)
				if len(pv) > 80 {
					pv = pv[:80] + "..."
				}
				sf.literals = append(sf.literals, literalHit{
					line:    fset.Position(lit.Pos()).Line,
					preview: pv,
				})
			}
			return true
		})

		out = append(out, sf)
	}
	return out
}

func TestHarnessGlueSiblingImports(t *testing.T) {
	files := scanBoxesProdFiles(t)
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
		want := slices.Clone(allowedSiblingImports[f.name])
		slices.Sort(want)
		if !slices.Equal(siblings, want) {
			t.Errorf("%s (owner %q): sibling harness imports = %v, want %v (shrink allowedSiblingImports when fixed; never add new sibling leaks)",
				f.name, f.owner, siblings, want)
		}
	}
	for name, want := range allowedSiblingImports {
		if !seenGlue[name] {
			t.Errorf("allowedSiblingImports lists %q which is not a named harness glue file", name)
		}
		if len(want) == 0 {
			t.Errorf("allowedSiblingImports[%q] is empty; remove stale entry", name)
		}
	}
}

func TestSharedFilesNoNewHarnessImports(t *testing.T) {
	files := scanBoxesProdFiles(t)
	seenShared := map[string]bool{}
	for _, f := range files {
		if f.owner != "" {
			continue
		}
		seenShared[f.name] = true
		want := slices.Clone(allowedSharedImports[f.name])
		slices.Sort(want)
		if !slices.Equal(f.harnessImports, want) {
			t.Errorf("%s: harness imports = %v, want %v (shrink allowedSharedImports when cleaned; never add new harness imports to shared files)",
				f.name, f.harnessImports, want)
		}
	}
	for name, want := range allowedSharedImports {
		if !seenShared[name] {
			t.Errorf("allowedSharedImports lists %q which is not a shared production file", name)
		}
		if len(want) == 0 {
			t.Errorf("allowedSharedImports[%q] is empty; remove stale entry", name)
		}
	}
}

func TestSharedFilesNoNewHarnessLiterals(t *testing.T) {
	files := scanBoxesProdFiles(t)
	seenShared := map[string]bool{}
	for _, f := range files {
		if f.owner != "" {
			continue
		}
		seenShared[f.name] = true
		want := permanentSharedLiterals[f.name] + debtSharedLiterals[f.name]
		if len(f.literals) != want {
			var lines []string
			for _, h := range f.literals {
				lines = append(lines, strconv.Itoa(h.line)+":"+strconv.Quote(h.preview))
			}
			t.Errorf("%s: harness string literals count = %d (want %d = %d permanent + %d debt): [%s]",
				f.name, len(f.literals), want, permanentSharedLiterals[f.name], debtSharedLiterals[f.name], strings.Join(lines, ", "))
		}
	}
	for name, n := range permanentSharedLiterals {
		if !seenShared[name] {
			t.Errorf("permanentSharedLiterals lists %q which is not a shared production file", name)
		}
		if n <= 0 {
			t.Errorf("permanentSharedLiterals[%q] = %d; remove non-positive entry", name, n)
		}
	}
	for name, n := range debtSharedLiterals {
		if !seenShared[name] {
			t.Errorf("debtSharedLiterals lists %q which is not a shared production file", name)
		}
		if n <= 0 {
			t.Errorf("debtSharedLiterals[%q] = %d; remove non-positive entry", name, n)
		}
	}
}

func TestHarnessLiteralMatcher(t *testing.T) {
	for _, yes := range []string{
		"claude", "codex", "agy", "grok", "antigravity", "Antigravity",
		`s.harness='codex'`, `s.harness<>'claude'`, `IN ('claude','codex','agy')`,
		`SELECT 1 FROM agy_prompts`, `codex_lists`, `.grok/auth.json`, `["claude"]`,
		`AGY_CLI_DISABLE_AUTO_UPDATE=true`,
	} {
		if !harnessLiteralRE.MatchString(yes) {
			t.Errorf("harnessLiteralRE did not match %q", yes)
		}
	}
	for _, no := range []string{
		"", "plain text", "pedagogy", "demagogy", "grokking", "strategy", "agents", "agent_starts",
	} {
		if harnessLiteralRE.MatchString(no) {
			t.Errorf("harnessLiteralRE falsely matched %q", no)
		}
	}
}
