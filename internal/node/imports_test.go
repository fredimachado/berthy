package node_test

import (
	"os"
	"testing"

	"golang.org/x/tools/go/packages"
)

// TestNodeImportsNoAgent checks that the node, with everything it imports, depends on none of the agent's own packages,
// on every OS the CLI and the agent build for. kedgr node runs on every server, so it must not carry the agent's code;
// a check the two share lives in a leaf package both import, such as internal/listenaddr.
func TestNodeImportsNoAgent(t *testing.T) {
	refused := map[string]bool{
		"kedgr/internal/agent":  true,
		"kedgr/internal/deploy": true,
		"kedgr/internal/state":  true,
		"kedgr/internal/cli":    true,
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
			if refused[p.PkgPath] {
				t.Errorf("GOOS=%s: the node depends on %s", goos, p.PkgPath)
			}
		})
	}
}
