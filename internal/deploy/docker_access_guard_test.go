package deploy_test

import (
	"go/ast"
	"go/types"
	"testing"

	"golang.org/x/tools/go/packages"
)

// dockerAccessors are the Controller's only readers of its Engine and Hosts fields. Each answers nil unless both are set, so a
// controller with one and not the other reads exactly as one without Docker.
var dockerAccessors = map[string]bool{"engine": true, "hosts": true}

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
	ctrl, ok := pkg.Types.Scope().Lookup("Controller").Type().Underlying().(*types.Struct)
	if !ok {
		t.Fatal("deploy.Controller is not a struct")
	}
	fields := map[*types.Var]bool{}
	for i := 0; i < ctrl.NumFields(); i++ {
		if f := ctrl.Field(i); f.Name() == "Engine" || f.Name() == "Hosts" {
			fields[f] = true
		}
	}
	if len(fields) != 2 {
		t.Fatalf("deploy.Controller has %d of the fields Engine and Hosts", len(fields))
	}
	for _, f := range pkg.Syntax {
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv != nil && dockerAccessors[fn.Name.Name] {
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
				if s := pkg.TypesInfo.Selections[sel]; s != nil && s.Kind() == types.FieldVal && fields[s.Obj().(*types.Var)] {
					position := pkg.Fset.Position(sel.Pos())
					t.Errorf("%s:%d: reads Controller.%s directly; read it through c.engine() or c.hosts()", position.Filename, position.Line, sel.Sel.Name)
				}
				return true
			})
		}
	}
}
