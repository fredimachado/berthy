package agentclient

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/packages"
)

// Calls are resolved by object identity, so an alias or a new helper is covered.
func checkConnectionUses(files []*ast.File, info *types.Info, target types.Object) []token.Pos {
	var violations []token.Pos
	isError := func(expr ast.Expr) bool {
		return types.Identical(info.TypeOf(expr), types.Universe.Lookup("error").Type())
	}
	callObject := func(call *ast.CallExpr) types.Object {
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			return info.Uses[fun]
		case *ast.SelectorExpr:
			return info.Uses[fun.Sel]
		}
		return nil
	}
	for _, file := range files {
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			tracked := map[types.Object]bool{}
			if info.Defs[fn.Name] == target {
				for _, field := range fn.Type.Params.List {
					for _, name := range field.Names {
						if obj := info.Defs[name]; obj != nil && types.Identical(obj.Type(), types.Universe.Lookup("error").Type()) {
							tracked[obj] = true
						}
					}
				}
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || callObject(call) != target {
					return true
				}
				for _, arg := range call.Args {
					if !isError(arg) {
						continue
					}
					if id, ok := arg.(*ast.Ident); ok && info.ObjectOf(id) != nil {
						tracked[info.ObjectOf(id)] = true
					} else {
						violations = append(violations, arg.Pos())
					}
				}
				return true
			})
			if len(tracked) == 0 {
				continue
			}
			var stack []ast.Node
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				if id, ok := n.(*ast.Ident); ok && tracked[info.Uses[id]] {
					parent := stack[len(stack)-1]
					allowed := false
					switch p := parent.(type) {
					case *ast.CallExpr:
						obj := callObject(p)
						valid := obj == target || obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "errors" && (obj.Name() == "Is" || obj.Name() == "As")
						if valid {
							for _, arg := range p.Args {
								if arg == id {
									allowed = true
								}
							}
						}
					case *ast.BinaryExpr:
						if p.Op == token.EQL || p.Op == token.NEQ {
							other := p.X
							if other == id {
								other = p.Y
							}
							if nilID, ok := other.(*ast.Ident); ok && nilID.Name == "nil" {
								allowed = true
							}
						}
					case *ast.ReturnStmt:
						for _, result := range p.Results {
							if result == id {
								allowed = true
							}
						}
					case *ast.AssignStmt:
						for _, lhs := range p.Lhs {
							if lhs == id {
								allowed = true
							}
						}
					}
					if !allowed {
						violations = append(violations, id.Pos())
					}
				}
				stack = append(stack, n)
				return true
			})
		}
	}
	return violations
}

func TestConnectionDiagnosticsDoNotFormatErrors(t *testing.T) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports, Dir: filepath.Join("..", "..")}
	loaded, err := packages.Load(cfg, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(loaded) != 0 {
		t.Fatal("loading module packages failed")
	}
	var target types.Object
	for _, pkg := range loaded {
		if pkg.PkgPath == "kedgr/internal/agentclient" {
			target = pkg.Types.Scope().Lookup("ConnectionMessage")
		}
	}
	if target == nil {
		t.Fatal("agentclient.ConnectionMessage not found")
	}
	for _, pkg := range loaded {
		for _, pos := range checkConnectionUses(pkg.Syntax, pkg.TypesInfo, target) {
			position := pkg.Fset.Position(pos)
			name := "unknown"
			for _, file := range pkg.Syntax {
				for _, decl := range file.Decls {
					if fn, ok := decl.(*ast.FuncDecl); ok && fn.Pos() <= pos && pos <= fn.End() {
						name = fn.Name.Name
					}
				}
			}
			t.Errorf("%s.%s %s:%d: use the fixed ConnectionMessage classification, not the transport error", pkg.PkgPath, name, position.Filename, position.Line)
		}
	}
}
