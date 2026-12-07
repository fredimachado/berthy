package agentclient

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// The state and archive downloads outlive the 30 s limit of an ordinary request only through the stream client. The
// synctest tests drive their unexported bodies with a client NewStreamClient built; this guard pins the public entry
// points to that client (review S3-F5): each body is one return of its unexported body, given a direct NewStreamClient()
// call as the client, and neither names NewHTTPClient nor builds an http.Client or http.Transport.
func TestHandoffDownloadsUseTheStreamClient(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	found := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}
			body := map[string]string{"DownloadHandoffState": "downloadHandoffState", "OpenHandoffArchive": "openHandoffArchive"}[fn.Name.Name]
			if body == "" {
				continue
			}
			found[fn.Name.Name] = true
			if msg := streamClientUse(fn, body); msg != "" {
				t.Errorf("%s: %s", fn.Name.Name, msg)
			}
		}
	}
	if !found["DownloadHandoffState"] || !found["OpenHandoffArchive"] {
		t.Fatalf("found %v, want both downloads", found)
	}
}

// streamClientUse returns what is wrong with fn as a download entry point that passes NewStreamClient() to body, or "".
func streamClientUse(fn *ast.FuncDecl, body string) string {
	if fn.Body == nil || len(fn.Body.List) != 1 {
		return "the body is not a single return"
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return "the body is not a single return"
	}
	call, ok := ret.Results[0].(*ast.CallExpr)
	if id, isIdent := callName(call); !ok || !isIdent || id != body || len(call.Args) < 2 {
		return "it does not return " + body + "(ctx, client, ...)"
	}
	client, ok := call.Args[1].(*ast.CallExpr)
	if id, isIdent := callName(client); !ok || !isIdent || id != "NewStreamClient" || len(client.Args) != 0 {
		return "its client is not a direct NewStreamClient() call"
	}
	var bad string
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			if x.Name == "NewHTTPClient" {
				bad = "it names NewHTTPClient"
			}
		case *ast.SelectorExpr:
			if pkg, ok := x.X.(*ast.Ident); ok && pkg.Name == "http" && (x.Sel.Name == "Client" || x.Sel.Name == "Transport") {
				bad = "it builds an http." + x.Sel.Name
			}
		}
		return true
	})
	return bad
}

// callName is the name a call calls when it is a plain identifier.
func callName(call *ast.CallExpr) (string, bool) {
	if call == nil {
		return "", false
	}
	id, ok := call.Fun.(*ast.Ident)
	if !ok {
		return "", false
	}
	return id.Name, true
}
