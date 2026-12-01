package agentclient

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/packages"
)

func TestConnectionGuardDetectsRawError(t *testing.T) {
	cases := []struct {
		name, body string
		want       bool
	}{
		{"error method", `return "failed: " + err.Error()`, true},
		{"format error", `return fmt.Sprintf("%q", err)`, true},
		{"errorf", `return fmt.Errorf("%v", err).Error()`, true},
		{"string format", `return fmt.Sprintf("%s", err)`, true},
		{"printed error", `fmt.Fprintf(nil, "%v", err); return "fixed"`, true},
		{"unused error text", `_ = err.Error(); return "connection failed"`, false},
		{"indirect", `detail := err.Error(); message := "failed: " + detail; return message`, true},
		{"safe classification", `return "connection failed"`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := `package fixture; import "fmt"; var _ = fmt.Sprintf; func message(err error) string { ` + tc.body + ` }`
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "fixture.go", src, 0)
			if err != nil {
				t.Fatal(err)
			}
			info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
			conf := types.Config{Importer: importer.Default()}
			if _, err := conf.Check("fixture", fset, []*ast.File{file}, info); err != nil {
				t.Fatal(err)
			}
			fn := file.Decls[len(file.Decls)-1].(*ast.FuncDecl)
			got := len(rawConnectionErrors(fn, info)) != 0
			if got != tc.want {
				t.Errorf("message: raw error detected = %v, want %v", got, tc.want)
			}
		})
	}
}

// The guard follows local assignments into returned or printed messages. Calls to
// ConnectionMessage classify their error input, so it is not message text.
func rawConnectionErrors(fn *ast.FuncDecl, info *types.Info) []token.Pos {
	bindings := map[types.Object][]ast.Expr{}
	var roots []ast.Expr
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				if i >= len(x.Rhs) {
					break
				}
				if id, ok := lhs.(*ast.Ident); ok {
					obj := info.ObjectOf(id)
					if obj != nil {
						bindings[obj] = append(bindings[obj], x.Rhs[i])
					}
				} else if sel, ok := lhs.(*ast.SelectorExpr); ok && (fn.Name.Name != "runContextList" || sel.Sel.Name == "Check") {
					roots = append(roots, x.Rhs[i])
				}
			}
		case *ast.ValueSpec:
			for i, id := range x.Names {
				if i < len(x.Values) {
					bindings[info.ObjectOf(id)] = append(bindings[info.ObjectOf(id)], x.Values[i])
				}
			}
		case *ast.ReturnStmt:
			roots = append(roots, x.Results...)
		case *ast.CallExpr:
			if fn.Name.Name == "runContextList" {
				ast.Inspect(x, func(n ast.Node) bool {
					if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Check" {
						roots = append(roots, x)
						return false
					}
					return true
				})
				break
			}
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				if sel.Sel.Name == "Encode" || sel.Sel.Name == "Fprint" || sel.Sel.Name == "Fprintf" || sel.Sel.Name == "Fprintln" {
					roots = append(roots, x)
				}
			}
		}
		return true
	})
	errType := types.Universe.Lookup("error").Type().Underlying().(*types.Interface)
	isError := func(expr ast.Expr) bool {
		typ := info.TypeOf(expr)
		return typ != nil && types.Implements(typ, errType)
	}
	var violations []token.Pos
	visited := map[types.Object]bool{}
	var visit func(ast.Expr)
	visit = func(expr ast.Expr) {
		if expr == nil {
			return
		}
		if id, ok := expr.(*ast.Ident); ok {
			obj := info.ObjectOf(id)
			if obj != nil && !visited[obj] {
				visited[obj] = true
				for _, value := range bindings[obj] {
					visit(value)
				}
			}
			return
		}
		if call, ok := expr.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if sel.Sel.Name == "ConnectionMessage" {
					return
				}
				if sel.Sel.Name == "Error" && isError(sel.X) {
					violations = append(violations, call.Pos())
				}
				if id, ok := sel.X.(*ast.Ident); ok {
					if pkg, ok := info.Uses[id].(*types.PkgName); ok && pkg.Imported().Path() == "fmt" {
						for _, arg := range call.Args {
							if isError(arg) {
								violations = append(violations, arg.Pos())
							}
						}
					}
				}
			}
		}
		ast.Inspect(expr, func(n ast.Node) bool {
			if n == nil || n == expr {
				return true
			}
			if child, ok := n.(ast.Expr); ok {
				visit(child)
				return false
			}
			return true
		})
	}
	for _, root := range roots {
		visit(root)
	}
	return violations
}

func TestConnectionDiagnosticsDoNotFormatErrors(t *testing.T) {
	targets := map[string]map[string]bool{
		"agentclient": {"ConnectionMessage": false, "HostedEnvironments": false},
		"cli":         {"printAgentRequestError": false, "runContextList": false},
		"mcp":         {"send": false},
	}
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports, Dir: ".."}
	loaded, err := packages.Load(cfg, "./agentclient", "./cli", "./mcp")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(loaded) != 0 {
		t.Fatal("loading diagnostic packages failed")
	}
	for _, pkg := range loaded {
		names, ok := targets[pkg.Name]
		if !ok {
			t.Fatalf("unexpected package %s", pkg.PkgPath)
		}
		for _, file := range pkg.Syntax {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				if _, ok := names[fn.Name.Name]; !ok {
					continue
				}
				if names[fn.Name.Name] {
					t.Fatalf("duplicate guarded function %s.%s", pkg.Name, fn.Name.Name)
				}
				names[fn.Name.Name] = true
				for _, pos := range rawConnectionErrors(fn, pkg.TypesInfo) {
					p := pkg.Fset.Position(pos)
					t.Errorf("%s.%s: raw error reaches a diagnostic at %s:%d", pkg.Name, fn.Name.Name, filepath.Base(p.Filename), p.Line)
				}
			}
		}
	}
	for pkg, names := range targets {
		for name, found := range names {
			if !found {
				t.Errorf("guarded function %s.%s not found", pkg, name)
			}
		}
	}
}
