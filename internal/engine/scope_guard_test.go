package engine_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"

	"kedgr/internal/engine"
)

func scopeMethodNames(t reflect.Type) map[string]bool {
	names := map[string]bool{}
	for i := 0; i < t.NumMethod(); i++ {
		names[t.Method(i).Name] = true
	}
	return names
}

var (
	clusterMethods = scopeMethodNames(reflect.TypeOf((*engine.Cluster)(nil)).Elem())
	hostMethods    = scopeMethodNames(reflect.TypeOf((*engine.Host)(nil)).Elem())
)

// hostAsksOfClusters returns each type assertion whose operand is a cluster value, an interface with only Cluster methods,
// and whose asserted type has a Host method. Such an assertion fails once the cluster value is no host.
func hostAsksOfClusters(files []*ast.File, info *types.Info) []token.Pos {
	var found []token.Pos
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			x, ok := n.(*ast.TypeAssertExpr)
			if !ok || x.Type == nil {
				return true
			}
			operand, ok := info.TypeOf(x.X).Underlying().(*types.Interface)
			if !ok || operand.NumMethods() == 0 {
				return true
			}
			for i := 0; i < operand.NumMethods(); i++ {
				if !clusterMethods[operand.Method(i).Name()] {
					return true
				}
			}
			asked := info.TypeOf(x.Type)
			sets := []*types.MethodSet{types.NewMethodSet(asked)}
			if _, isInterface := asked.Underlying().(*types.Interface); !isInterface {
				sets = append(sets, types.NewMethodSet(types.NewPointer(asked)))
			}
			for _, set := range sets {
				for i := 0; i < set.Len(); i++ {
					if hostMethods[set.At(i).Obj().Name()] {
						found = append(found, x.Pos())
						return true
					}
				}
			}
			return true
		})
	}
	return found
}

func checkFixture(t *testing.T, src string) []token.Pos {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "fixture.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
	if _, err = (&types.Config{}).Check("fixture", fset, []*ast.File{f}, info); err != nil {
		t.Fatal(err)
	}
	return hostAsksOfClusters([]*ast.File{f}, info)
}

func TestHostAsksOfClustersSeesTheFixtures(t *testing.T) {
	const cluster = `package fixture
type Engine interface {
	InspectService(string) error
	ServiceTasks(string) error
}
`
	if got := checkFixture(t, cluster+`func f(e Engine) { _, _ = e.(interface{ Exec(string) error }) }`); len(got) != 1 {
		t.Fatalf("a cluster asked for Exec: %d findings, want 1", len(got))
	}
	if got := checkFixture(t, cluster+`func f(e Engine) { _, _ = e.(interface{ InventoryServices() error }) }`); len(got) != 0 {
		t.Fatalf("a cluster asked for InventoryServices: %d findings, want 0", len(got))
	}
}

func TestClusterValuesAreNotAskedForHostMethods(t *testing.T) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports, Dir: filepath.Join("..", "..")}
	loaded, err := packages.Load(cfg, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(loaded) != 0 {
		t.Fatal("loading module packages failed")
	}
	for _, pkg := range loaded {
		if pkg.PkgPath == "kedgr/internal/engine" || strings.HasPrefix(pkg.PkgPath, "kedgr/internal/engine/") {
			continue
		}
		for _, pos := range hostAsksOfClusters(pkg.Syntax, pkg.TypesInfo) {
			position := pkg.Fset.Position(pos)
			t.Errorf("%s:%d: a cluster value is asked for a Host method; look the Host up by server name", position.Filename, position.Line)
		}
	}
}
