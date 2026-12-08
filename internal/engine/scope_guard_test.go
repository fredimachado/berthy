package engine_test

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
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

var (
	moduleOnce   sync.Once
	modulePkgs   []*packages.Package
	moduleFailed error
)

// loadModule loads the production files of every package of the module, with types, once for all the guards.
func loadModule(t *testing.T) []*packages.Package {
	t.Helper()
	moduleOnce.Do(func() {
		cfg := &packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports, Dir: filepath.Join("..", "..")}
		modulePkgs, moduleFailed = packages.Load(cfg, "./...")
		if moduleFailed == nil && packages.PrintErrors(modulePkgs) != 0 {
			moduleFailed = errors.New("loading module packages failed")
		}
	})
	if moduleFailed != nil {
		t.Fatal(moduleFailed)
	}
	return modulePkgs
}

// enginePackage is the loaded internal/engine package.
func enginePackage(t *testing.T) *packages.Package {
	t.Helper()
	for _, pkg := range loadModule(t) {
		if pkg.PkgPath == "kedgr/internal/engine" {
			return pkg
		}
	}
	t.Fatal("internal/engine was not loaded")
	return nil
}

func TestClusterValuesAreNotAskedForHostMethods(t *testing.T) {
	for _, pkg := range loadModule(t) {
		if pkg.PkgPath == "kedgr/internal/engine" || strings.HasPrefix(pkg.PkgPath, "kedgr/internal/engine/") {
			continue
		}
		for _, pos := range hostAsksOfClusters(pkg.Syntax, pkg.TypesInfo) {
			position := pkg.Fset.Position(pos)
			t.Errorf("%s:%d: a cluster value is asked for a Host method; look the Host up by server name", position.Filename, position.Line)
		}
	}
}

func TestEngineIsNotAHost(t *testing.T) {
	for name := range scopeMethodNames(reflect.TypeOf((*engine.Engine)(nil))) {
		if hostMethods[name] {
			t.Errorf("*Engine.%s is a Host method; the Engine hands out the Host of a server by name", name)
		}
	}
}

// exportedMethods names the exported methods of *T, promoted ones included, for the unexported type T of internal/engine.
func exportedMethods(t *testing.T, pkg *packages.Package, name string) map[string]bool {
	t.Helper()
	obj, ok := pkg.Types.Scope().Lookup(name).(*types.TypeName)
	if !ok {
		t.Fatalf("internal/engine has no type %s", name)
	}
	names := map[string]bool{}
	set := types.NewMethodSet(types.NewPointer(obj.Type()))
	for i := 0; i < set.Len(); i++ {
		if m := set.At(i).Obj(); m.Exported() {
			names[m.Name()] = true
		}
	}
	return names
}

func TestDaemonAndManagerExportOnlyTheirScope(t *testing.T) {
	pkg := enginePackage(t)
	for _, scope := range []struct {
		typ  string
		want map[string]bool
	}{{"daemon", hostMethods}, {"manager", clusterMethods}} {
		got := exportedMethods(t, pkg, scope.typ)
		for name := range got {
			if !scope.want[name] {
				t.Errorf("*%s exports %s, which is not in its scope", scope.typ, name)
			}
		}
		for name := range scope.want {
			if !got[name] {
				t.Errorf("*%s lacks %s of its scope", scope.typ, name)
			}
		}
	}
}

// yieldsHost reports whether a value of type typ is, or holds as an element or a result, a Host: the interface, or any type
// that implements it.
func yieldsHost(typ types.Type, host *types.Interface, seen map[types.Type]bool) bool {
	if seen[typ] {
		return false
	}
	seen[typ] = true
	if types.Implements(typ, host) {
		return true
	}
	if _, isPointer := typ.Underlying().(*types.Pointer); !isPointer {
		if _, isInterface := typ.Underlying().(*types.Interface); !isInterface && types.Implements(types.NewPointer(typ), host) {
			return true
		}
	}
	switch u := typ.Underlying().(type) {
	case *types.Slice:
		return yieldsHost(u.Elem(), host, seen)
	case *types.Array:
		return yieldsHost(u.Elem(), host, seen)
	case *types.Map:
		return yieldsHost(u.Elem(), host, seen)
	case *types.Chan:
		return yieldsHost(u.Elem(), host, seen)
	case *types.Pointer:
		return yieldsHost(u.Elem(), host, seen)
	case *types.Signature:
		return resultsYieldHost(u, host)
	}
	return false
}

func resultsYieldHost(sig *types.Signature, host *types.Interface) bool {
	for i := 0; i < sig.Results().Len(); i++ {
		if yieldsHost(sig.Results().At(i).Type(), host, map[types.Type]bool{}) {
			return true
		}
	}
	return false
}

// hostHandOuts names every exported function, variable, method and field of the package scope whose value is or yields a Host.
func hostHandOuts(scope *types.Scope) []string {
	host := scope.Lookup("Host").Type().Underlying().(*types.Interface)
	var found []string
	for _, name := range scope.Names() {
		switch obj := scope.Lookup(name).(type) {
		case *types.Func:
			if obj.Exported() && resultsYieldHost(obj.Type().(*types.Signature), host) {
				found = append(found, name)
			}
		case *types.Var:
			if obj.Exported() && yieldsHost(obj.Type(), host, map[types.Type]bool{}) {
				found = append(found, name)
			}
		case *types.TypeName:
			if !obj.Exported() {
				continue
			}
			// A pointer to an interface has no methods, so an interface's own method set is the one its values offer.
			set, label := types.NewMethodSet(types.NewPointer(obj.Type())), "(*"+name+")."
			if types.IsInterface(obj.Type()) {
				set, label = types.NewMethodSet(obj.Type()), name+"."
			}
			for i := 0; i < set.Len(); i++ {
				m := set.At(i).Obj()
				if m.Exported() && resultsYieldHost(m.Type().(*types.Signature), host) {
					found = append(found, label+m.Name())
				}
			}
			if st, ok := obj.Type().Underlying().(*types.Struct); ok {
				for i := 0; i < st.NumFields(); i++ {
					if f := st.Field(i); f.Exported() && yieldsHost(f.Type(), host, map[types.Type]bool{}) {
						found = append(found, name+"."+f.Name())
					}
				}
			}
		}
	}
	return found
}

// checkPackage type-checks the fixture source as one package.
func checkPackage(t *testing.T, src string) (*types.Package, *ast.File, *types.Info) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "fixture.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	pkg, err := (&types.Config{}).Check("fixture", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	return pkg, f, info
}

func TestHostHandOutsSeesAnInterfaceMethod(t *testing.T) {
	pkg, _, _ := checkPackage(t, `package fixture
type Host interface{ Exec(string) error }
type Cluster interface{ AgentHost() Host }
type Hosts struct{}
func (*Hosts) Host(string) (Host, error) { return nil, nil }
`)
	if got, want := hostHandOuts(pkg.Scope()), []string{"Cluster.AgentHost", "(*Hosts).Host"}; !slices.Equal(got, want) {
		t.Errorf("hand-outs %v; want %v", got, want)
	}
}

// The engine hands a Host out only for a server name: through Hosts.Host, a lookup of its own, or through a Resolver,
// which shares the lookup with the rest of one request.
func TestEngineHandsOutHostsOnlyByName(t *testing.T) {
	want := []string{"(*Hosts).Host", "(*Resolver).Host"}
	if found := hostHandOuts(enginePackage(t).Types.Scope()); !slices.Equal(found, want) {
		t.Errorf("internal/engine hands out a Host through %v; want only %v", found, want)
	}
}

// builderReferences returns each identifier in the files that refers to a function isBuilder accepts: a call, and also a
// function value taken from it, such as a local alias that is called later.
func builderReferences(files []*ast.File, info *types.Info, isBuilder func(*types.Func) bool) []*ast.Ident {
	var found []*ast.Ident
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				if fn, ok := info.Uses[id].(*types.Func); ok && isBuilder(fn) {
					found = append(found, id)
				}
			}
			return true
		})
	}
	return found
}

func TestBuilderReferencesSeesALocalAlias(t *testing.T) {
	pkg, f, info := checkPackage(t, `package fixture
func New(string) int { return 0 }
func f() int {
	build := New
	return build("socket")
}
`)
	builder := pkg.Scope().Lookup("New")
	if got := builderReferences([]*ast.File{f}, info, func(fn *types.Func) bool { return fn == builder }); len(got) != 1 {
		t.Errorf("references to New through a local alias: %d; want 1", len(got))
	}
}

func TestOnlyTheCompositionRootBuildsAnEngine(t *testing.T) {
	builders := map[string]bool{"New": true, "Assemble": true, "NewEventHub": true}
	isBuilder := func(fn *types.Func) bool {
		return fn.Pkg() != nil && fn.Pkg().Path() == "kedgr/internal/engine" && builders[fn.Name()] && fn.Type().(*types.Signature).Recv() == nil
	}
	for _, pkg := range loadModule(t) {
		if pkg.PkgPath == "kedgr/internal/cli" || pkg.PkgPath == "kedgr/internal/engine" || strings.HasPrefix(pkg.PkgPath, "kedgr/internal/engine/") {
			continue
		}
		for _, id := range builderReferences(pkg.Syntax, pkg.TypesInfo, isBuilder) {
			position := pkg.Fset.Position(id.Pos())
			t.Errorf("%s:%d: engine.%s is used outside the composition root in internal/cli", position.Filename, position.Line, id.Name)
		}
	}
}
