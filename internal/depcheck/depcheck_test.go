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
	"slices"
	"sort"
	"strings"
	"testing"
)

const module = "github.com/afq984/noclip/"
const hub = module + "internal/hub"
const herdr = module + "internal/herdrsock"

var roots = []string{
	"internal/agentcli", "internal/agentsock", "internal/agentwire", "internal/hub/channel", "internal/agentcli/codexinstall",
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
	}
	c.inspectAllTypes()
	sort.Strings(c.violations)
	for _, violation := range c.violations {
		t.Error(violation)
	}
}

func TestForbiddenDependencies(t *testing.T) {
	c := newChecker(t, filepath.Join("..", ".."))
	c.inspectImports(module + "internal/depcheck/testdata/forbidden")
	c.inspectAllTypes()
	sort.Strings(c.violations)
	got := strings.Join(c.violations, "\n")
	for _, want := range []string{
		"imports internal/screen", "uses herdrsock.Client", "reads hub.Agent.Status",
		"forbidden/helper reads hub.Agent.Status", "reads herdrsock.AgentInfo.Ready",
		"via AgentView reads hub.Agent.Status", "asserts access to SendText",
		"uses hub.Coordinator", "asserts access to Call", "imports reflect", "imports unsafe",
	} {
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
	typeInfo   map[string]*types.Info
	violations []string
}

func newChecker(t *testing.T, root string) *checker {
	return &checker{t: t, root: root, files: token.NewFileSet(), packages: make(map[string]*types.Package),
		parsed: make(map[string][]*ast.File), seen: make(map[string]bool), typeInfo: make(map[string]*types.Info)}
}

func blocked(path string) bool {
	if !strings.HasPrefix(path, module) {
		return path == "reflect" || path == "unsafe"
	}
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
	info := &types.Info{
		Uses:       make(map[*ast.Ident]types.Object),
		Selections: make(map[*ast.SelectorExpr]*types.Selection),
		Types:      make(map[ast.Expr]types.TypeAndValue),
	}
	cfg := types.Config{Importer: c, Error: func(error) {}}
	pkg, _ := cfg.Check(path, c.files, c.load(path), info)
	c.packages[path] = pkg
	c.typeInfo[path] = info
	return pkg, nil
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

func (c *checker) inspectAllTypes() {
	for path := range c.seen {
		_, _ = c.Import(path)
	}
	for path := range c.seen {
		c.inspectTypes(path, c.typeInfo[path])
	}
}

func (c *checker) inspectTypes(path string, info *types.Info) {
	for _, obj := range info.Uses {
		if obj.Pkg() == nil || obj.Parent() != obj.Pkg().Scope() {
			continue
		}
		switch obj.Pkg().Path() {
		case hub:
			if path != hub && obj.Name() == "Coordinator" {
				c.report(path, "uses hub.Coordinator")
			}
		case herdr:
			if path == herdr {
				continue
			}
			switch obj.Name() {
			case "Identity", "AgentInfo", "PaneInfo", "Process":
			default:
				c.report(path, "uses herdrsock.%s", obj.Name())
			}
		}
	}
	for _, sel := range info.Selections {
		if method, ok := sel.Obj().(*types.Func); ok && method.Pkg() != nil && method.Pkg().Path() == hub &&
			(method.Name() == "Call" || method.Name() == "Watch") {
			c.report(path, "calls hub.Coordinator.%s", method.Name())
		}
		field, ok := sel.Obj().(*types.Var)
		if !ok || !field.IsField() {
			continue
		}
		// Walk promoted fields to the type declaring the final selection.
		recv := sel.Recv()
		for _, index := range sel.Index()[:len(sel.Index())-1] {
			recv = indirect(recv).Underlying().(*types.Struct).Field(index).Type()
		}
		recv = indirect(recv)
		name := field.Name()
		switch {
		case c.sameStruct(recv, hub, "Agent") && slices.Contains([]string{
			"Status", "StateSeq", "CompletionSeq", "Since", "TurnStartedAt", "SettledAt", "Ask", "Answered", "Line2",
		}, name):
			via := ""
			if named, ok := recv.(*types.Named); ok && named.Obj().Name() != "Agent" {
				via = "via " + named.Obj().Name() + " "
			}
			c.report(path, "%sreads hub.Agent.%s", via, name)
		case c.sameStruct(recv, herdr, "AgentInfo") && !slices.Contains([]string{"Terminal", "Pane", "Agent", "Name"}, name):
			c.report(path, "reads herdrsock.AgentInfo.%s", name)
		case c.sameStruct(recv, herdr, "PaneInfo") && !slices.Contains([]string{"ID", "Terminal", "Agent", "Label"}, name):
			c.report(path, "reads herdrsock.PaneInfo.%s", name)
		}
	}
	for _, file := range c.load(path) {
		ast.Inspect(file, func(node ast.Node) bool {
			switch stmt := node.(type) {
			case *ast.TypeAssertExpr:
				if stmt.Type != nil {
					c.inspectAssertion(path, info.TypeOf(stmt.Type))
				}
			case *ast.TypeSwitchStmt:
				for _, clause := range stmt.Body.List {
					for _, expr := range clause.(*ast.CaseClause).List {
						c.inspectAssertion(path, info.TypeOf(expr))
					}
				}
			}
			return true
		})
	}
}

func (c *checker) sameStruct(recv types.Type, path, name string) bool {
	if pkg := c.packages[path]; pkg != nil {
		if obj := pkg.Scope().Lookup(name); obj != nil {
			return types.Identical(recv.Underlying(), obj.Type().Underlying())
		}
	}
	return false
}

func (c *checker) inspectAssertion(path string, typ types.Type) {
	if typ == nil {
		return
	}
	iface, ok := typ.Underlying().(*types.Interface)
	if !ok {
		return
	}
	for method := range iface.Methods() {
		switch method.Name() {
		case "SendText", "SendKeys", "PaneRead", "Call", "Watch":
			c.report(path, "asserts access to %s", method.Name())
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
