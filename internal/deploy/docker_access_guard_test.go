package deploy_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"testing"

	"golang.org/x/tools/go/packages"
)

// directDockerReads returns each selector in the files that reads the Engine or Hosts field of the package's Controller outside
// its accessors engine and hosts. Each accessor answers nil unless both fields are set, so a controller with one and not the
// other reads exactly as one without Docker.
func directDockerReads(t *testing.T, pkg *types.Package, files []*ast.File, info *types.Info) []*ast.SelectorExpr {
	t.Helper()
	named := pkg.Scope().Lookup("Controller").Type()
	ctrl, ok := named.Underlying().(*types.Struct)
	if !ok {
		t.Fatal("Controller is not a struct")
	}
	fields := map[*types.Var]bool{}
	for i := 0; i < ctrl.NumFields(); i++ {
		if f := ctrl.Field(i); f.Name() == "Engine" || f.Name() == "Hosts" {
			fields[f] = true
		}
	}
	if len(fields) != 2 {
		t.Fatalf("Controller has %d of the fields Engine and Hosts", len(fields))
	}
	// The exemption is the accessor methods of *Controller themselves, by their go/types identity: a method of the same name on
	// another receiver still reads the fields directly.
	accessors := map[types.Object]bool{}
	for _, name := range []string{"engine", "hosts"} {
		m, _, _ := types.LookupFieldOrMethod(types.NewPointer(named), false, pkg, name)
		if fn, ok := m.(*types.Func); !ok || fn.Type().(*types.Signature).Recv() == nil {
			t.Fatalf("*Controller has no method %s", name)
		}
		accessors[m] = true
	}
	return fieldReads(files, info, fields, accessors)
}

// fieldReads returns each selector in the files that reads one of fields, outside the functions in skip. An assignment to
// the field is not a read.
func fieldReads(files []*ast.File, info *types.Info, fields map[*types.Var]bool, skip map[types.Object]bool) []*ast.SelectorExpr {
	var found []*ast.SelectorExpr
	for _, f := range files {
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && skip[info.Defs[fn.Name]] {
				continue
			}
			written := map[ast.Expr]bool{}
			ast.Inspect(decl, func(n ast.Node) bool {
				if as, ok := n.(*ast.AssignStmt); ok {
					for _, lhs := range as.Lhs {
						written[lhs] = true
					}
				}
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || written[sel] {
					return true
				}
				if s := info.Selections[sel]; s != nil && s.Kind() == types.FieldVal && fields[s.Obj().(*types.Var)] {
					found = append(found, sel)
				}
				return true
			})
		}
	}
	return found
}

func TestDirectDockerReadsExemptsOnlyTheControllersAccessors(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "fixture.go", `package fixture
type Controller struct{ Engine, Hosts any }
func (c *Controller) engine() any {
	if c.Engine == nil || c.Hosts == nil {
		return nil
	}
	return c.Engine
}
func (c *Controller) hosts() any {
	if c.Engine == nil || c.Hosts == nil {
		return nil
	}
	return c.Hosts
}
type Session struct{ c *Controller }
func (s *Session) engine() any { return s.c.Engine }
`, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	pkg, err := (&types.Config{}).Check("fixture", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	got := directDockerReads(t, pkg, []*ast.File{f}, info)
	if len(got) != 1 || fset.Position(got[0].Pos()).Line != 16 {
		var lines []int
		for _, sel := range got {
			lines = append(lines, fset.Position(sel.Pos()).Line)
		}
		t.Errorf("direct reads on lines %v; want only line 16, Session.engine's", lines)
	}
}

func TestControllerReadsDockerOnlyThroughItsAccessors(t *testing.T) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	loaded, err := packages.Load(cfg, "kedgr/internal/deploy")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(loaded) != 0 || len(loaded) != 1 {
		t.Fatal("loading internal/deploy failed")
	}
	pkg := loaded[0]
	for _, sel := range directDockerReads(t, pkg.Types, pkg.Syntax, pkg.TypesInfo) {
		position := pkg.Fset.Position(sel.Pos())
		t.Errorf("%s:%d: reads Controller.%s directly; read it through c.engine() or c.hosts()", position.Filename, position.Line, sel.Sel.Name)
	}
}

// The agent reads the controller's Docker only through its exported methods, such as AgentHost: the agent's host lookup
// then has one owner, the controller's accessors above, which this guard's sibling keeps honest (rebase review R-F1).
func TestAgentReadsTheControllersDockerOnlyThroughItsMethods(t *testing.T) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	loaded, err := packages.Load(cfg, "kedgr/internal/agent")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(loaded) != 0 || len(loaded) != 1 {
		t.Fatal("loading internal/agent failed")
	}
	pkg := loaded[0]
	dep := pkg.Imports["kedgr/internal/deploy"]
	if dep == nil {
		t.Fatal("internal/agent does not import internal/deploy")
	}
	ctrl, ok := dep.Types.Scope().Lookup("Controller").Type().Underlying().(*types.Struct)
	if !ok {
		t.Fatal("Controller is not a struct")
	}
	fields := map[*types.Var]bool{}
	for i := 0; i < ctrl.NumFields(); i++ {
		if f := ctrl.Field(i); f.Name() == "Engine" || f.Name() == "Hosts" {
			fields[f] = true
		}
	}
	if len(fields) != 2 {
		t.Fatalf("Controller has %d of the fields Engine and Hosts", len(fields))
	}
	for _, sel := range fieldReads(pkg.Syntax, pkg.TypesInfo, fields, nil) {
		position := pkg.Fset.Position(sel.Pos())
		t.Errorf("%s:%d: reads deploy.Controller.%s directly; ask the controller, as with AgentHost", position.Filename, position.Line, sel.Sel.Name)
	}
}
