package depcheck

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const module = "github.com/afq984/noclip/"
const hub = module + "internal/hub"
const herdr = module + "internal/herdrsock"

var roots = []string{
	"internal/agentcli", "internal/agentsock", "internal/agentwire", "internal/hub/channel",
	"internal/hub/approvals",
}

func TestChannelDependencies(t *testing.T) {
	root := filepath.Join("..", "..")
	if runfiles := os.Getenv("TEST_SRCDIR"); runfiles != "" {
		root = filepath.Join(runfiles, os.Getenv("TEST_WORKSPACE"))
	}
	c := newChecker(t, root)
	for _, dir := range roots {
		if dir == "internal/hub/approvals" {
			if _, err := os.Stat(filepath.Join(root, dir)); os.IsNotExist(err) {
				continue
			}
		}
		c.inspectImports(module + dir)
		c.inspectTypes(module + dir)
	}
	for _, violation := range c.violations {
		t.Error(violation)
	}
}

func TestForbiddenDependencies(t *testing.T) {
	c := newChecker(t, filepath.Join("..", ".."))
	c.inspectImports(module + "internal/depcheck/testdata/forbidden")
	c.inspectTypes(module + "internal/depcheck/testdata/forbidden")
	sort.Strings(c.violations)
	got := strings.Join(c.violations, "\n")
	for _, want := range []string{"imports internal/screen", "uses herdrsock.Client", "reads hub.Agent.Status"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

type checker struct {
	t          *testing.T
	root       string
	files      *token.FileSet
	packages   map[string]*types.Package
	parsed     map[string][]*ast.File
	seen       map[string]bool
	violations []string
}

func newChecker(t *testing.T, root string) *checker {
	return &checker{t: t, root: root, files: token.NewFileSet(), packages: make(map[string]*types.Package),
		parsed: make(map[string][]*ast.File), seen: make(map[string]bool)}
}

func blocked(path string) bool {
	path = strings.TrimPrefix(path, module)
	for _, prefix := range []string{"internal/input", "internal/screen", "internal/transcript/conv"} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

func (c *checker) load(path string) []*ast.File {
	if files, ok := c.parsed[path]; ok {
		return files
	}
	dir := filepath.Join(c.root, strings.TrimPrefix(path, module))
	buildContext := build.Default
	if os.Getenv("TEST_SRCDIR") != "" {
		buildContext.BuildTags = []string{"bazel"}
	}
	p, err := buildContext.ImportDir(dir, 0)
	if err != nil {
		c.t.Fatal(err)
	}
	var files []*ast.File
	for _, name := range append(p.GoFiles, p.CgoFiles...) {
		file, err := parser.ParseFile(c.files, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			c.t.Fatal(err)
		}
		files = append(files, file)
	}
	c.parsed[path] = files
	return files
}

func (c *checker) Import(path string) (*types.Package, error) {
	if pkg := c.packages[path]; pkg != nil {
		return pkg, nil
	}
	if !strings.HasPrefix(path, module) || blocked(path) {
		// External types aren't relevant to the restrictions. An empty package
		// lets go/types still resolve repository types and selectors.
		pkg := types.NewPackage(path, filepath.Base(path))
		pkg.MarkComplete()
		return pkg, nil
	}
	return c.check(path, nil), nil
}

func (c *checker) check(path string, info *types.Info) *types.Package {
	cfg := types.Config{Importer: c, IgnoreFuncBodies: info == nil, Error: func(error) {}}
	pkg, _ := cfg.Check(path, c.files, c.load(path), info)
	c.packages[path] = pkg
	return pkg
}

func (c *checker) inspectImports(path string) {
	if c.seen[path] {
		return
	}
	c.seen[path] = true
	for _, file := range c.load(path) {
		for _, spec := range file.Imports {
			dep := strings.Trim(spec.Path.Value, "`\"")
			if blocked(dep) {
				c.report(path, "imports %s", strings.TrimPrefix(dep, module))
			}
			if strings.HasPrefix(dep, module) && !blocked(dep) {
				c.inspectImports(dep)
			}
		}
	}
}

func (c *checker) report(path, format string, args ...any) {
	c.violations = append(c.violations, strings.TrimPrefix(path, module)+" "+fmt.Sprintf(format, args...))
}

func (c *checker) inspectTypes(path string) {
	info := &types.Info{Uses: make(map[*ast.Ident]types.Object), Selections: make(map[*ast.SelectorExpr]*types.Selection)}
	c.check(path, info)
	for _, obj := range info.Uses {
		if obj.Pkg() == nil || obj.Pkg().Path() != herdr || obj.Parent() != obj.Pkg().Scope() {
			continue
		}
		switch obj.Name() {
		case "Identity", "AgentInfo", "PaneInfo", "Process":
		default:
			c.report(path, "uses herdrsock.%s", obj.Name())
		}
	}
	for _, sel := range info.Selections {
		field, ok := sel.Obj().(*types.Var)
		if !ok || !field.IsField() || field.Pkg() == nil || field.Pkg().Path() != hub {
			continue
		}
		switch field.Name() {
		case "Status", "StateSeq", "CompletionSeq", "Since", "TurnStartedAt", "SettledAt", "Ask", "Answered", "Line2":
			// A promoted field can belong to Agent even when the receiver is a wrapper.
			recv := sel.Recv()
			for _, index := range sel.Index()[:len(sel.Index())-1] {
				recv = indirect(recv).Underlying().(*types.Struct).Field(index).Type()
			}
			if named, ok := indirect(recv).(*types.Named); ok && named.Obj().Name() == "Agent" && named.Obj().Pkg().Path() == hub {
				c.report(path, "reads hub.Agent.%s", field.Name())
			}
		}
	}
}

func indirect(t types.Type) types.Type {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		return types.Unalias(p.Elem())
	}
	return t
}
