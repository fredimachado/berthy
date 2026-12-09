package nodeproto_test

import (
	"os"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// TestImportsStayLeaves checks that nodeproto, with everything it imports, uses only the standard library and the leaf
// packages dockername, metrics and scope, on every OS the CLI and the agent build for. The engine and the node both import
// nodeproto, so a module import here, or in one of those leaves, could make a cycle or pull agent code into the node.
// depguard refuses a direct import in nodeproto; this test also covers what the leaves import.
func TestImportsStayLeaves(t *testing.T) {
	allowed := map[string]bool{
		"kedgr/internal/nodeproto":  true,
		"kedgr/internal/dockername": true,
		"kedgr/internal/metrics":    true,
		"kedgr/internal/scope":      true,
	}
	for _, goos := range []string{"linux", "windows", "darwin"} {
		cfg := &packages.Config{Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps, Env: append(os.Environ(), "GOOS="+goos)}
		pkgs, err := packages.Load(cfg, ".")
		if err != nil {
			t.Fatal(err)
		}
		if packages.PrintErrors(pkgs) != 0 {
			t.Fatalf("GOOS=%s: the package does not load", goos)
		}
		packages.Visit(pkgs, nil, func(p *packages.Package) {
			first, _, _ := strings.Cut(p.PkgPath, "/")
			standard := !strings.Contains(first, ".") && first != "kedgr"
			if !standard && !allowed[p.PkgPath] {
				t.Errorf("GOOS=%s: nodeproto depends on %s", goos, p.PkgPath)
			}
		})
	}
}
