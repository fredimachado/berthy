package engine_test

import (
	"go/ast"
	"go/types"
	"slices"
	"sort"
	"testing"
)

// tokenSenders are the functions of internal/engine that build or write an HTTP request. TestRemoteRequestsCarryTheToken
// calls each of them, so a new sender must join that test before it joins this list.
var tokenSenders = []string{"(*client).get", "(*client).openEvents", "(*client).sendRequest", "(*client).upgrade", "(*daemon).Open"}

func TestEverySenderCarriesTheToken(t *testing.T) {
	pkg := enginePackage(t)
	if got := requestSenders(pkg.Syntax, pkg.TypesInfo); !slices.Equal(got, tokenSenders) {
		t.Errorf("functions that build or write an HTTP request: %v; want %v, each called by TestRemoteRequestsCarryTheToken", got, tokenSenders)
	}
}

// requestSenders names, sorted, each function in files that calls http.NewRequest, http.NewRequestWithContext or a
// request's Write or WriteProxy, a function literal counting as the function around it.
func requestSenders(files []*ast.File, info *types.Info) []string {
	found := map[string]bool{}
	for _, f := range files {
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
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
					found[funcDeclName(fd)] = true
				}
				return true
			})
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
