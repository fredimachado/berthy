package engine_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"sort"
	"testing"
)

// tokenSenders are the functions of internal/engine that build or write an HTTP request. TestRemoteRequestsCarryTheToken
// calls each of them, so a new sender must join that test before it joins this list.
var tokenSenders = []string{"(*client).get", "(*client).openEvents", "(*client).send", "(*client).upgrade", "(*daemon).Open", "(*daemon).RunCompose"}

func TestEverySenderCarriesTheToken(t *testing.T) {
	pkg := enginePackage(t)
	if got := requestSenders(pkg.Syntax, pkg.TypesInfo); !slices.Equal(got, tokenSenders) {
		t.Errorf("functions that build or write an HTTP request: %v; want %v, each called by TestRemoteRequestsCarryTheToken", got, tokenSenders)
	}
}

// The guard finds a sender wherever the package declares one: a method, and a function literal held by a package-level
// variable, named by that variable.
func TestRequestSendersFindsAFunctionVariable(t *testing.T) {
	files, info := checkWithHTTP(t, `package fixture

import "net/http"

type client struct{}

func (*client) get() { http.NewRequest("GET", "/", nil) }

var send = func() { http.NewRequest("GET", "/", nil) }

var quiet = func() {}

func plain() {}
`)
	if got, want := requestSenders(files, info), []string{"(*client).get", "send"}; !slices.Equal(got, want) {
		t.Errorf("senders %v; want %v", got, want)
	}
}

// checkWithHTTP type-checks src against a stand-in for net/http that declares only NewRequest, so the fixture needs no
// importer for the standard library.
func checkWithHTTP(t *testing.T, src string) ([]*ast.File, *types.Info) {
	t.Helper()
	fset := token.NewFileSet()
	httpFile, err := parser.ParseFile(fset, "http.go", `package http
type Request struct{}
func NewRequest(method, url string, body any) (*Request, error) { return nil, nil }
`, 0)
	if err != nil {
		t.Fatal(err)
	}
	httpPkg, err := (&types.Config{}).Check("net/http", fset, []*ast.File{httpFile}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(fset, "fixture.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	imports := importerFunc(func(path string) (*types.Package, error) {
		if path == "net/http" {
			return httpPkg, nil
		}
		return nil, fmt.Errorf("the fixture imports %s", path)
	})
	if _, err := (&types.Config{Importer: imports}).Check("fixture", fset, []*ast.File{f}, info); err != nil {
		t.Fatal(err)
	}
	return []*ast.File{f}, info
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

// requestSenders names, sorted, each function in files that calls http.NewRequest, http.NewRequestWithContext or a
// request's Write or WriteProxy, a function literal counting as the function around it. A package-level variable's value,
// such as a function literal, counts under the variable's name.
func requestSenders(files []*ast.File, info *types.Info) []string {
	found := map[string]bool{}
	sends := func(name string, n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			fn, ok := info.Uses[sel.Sel].(*types.Func)
			if !ok {
				return true
			}
			switch fn.FullName() {
			case "net/http.NewRequest", "net/http.NewRequestWithContext", "(*net/http.Request).Write", "(*net/http.Request).WriteProxy":
				found[name] = true
			}
			return true
		})
	}
	for _, f := range files {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Body != nil {
					sends(funcDeclName(d), d.Body)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, value := range vs.Values {
						name := vs.Names[0].Name
						if i < len(vs.Names) {
							name = vs.Names[i].Name
						}
						sends(name, value)
					}
				}
			}
		}
	}
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// funcDeclName is "(*T).M" for a method with a pointer receiver, "T.M" for a value receiver, and the name of a function.
func funcDeclName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	switch recv := fd.Recv.List[0].Type.(type) {
	case *ast.StarExpr:
		if id, ok := recv.X.(*ast.Ident); ok {
			return "(*" + id.Name + ")." + fd.Name.Name
		}
	case *ast.Ident:
		return recv.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}
