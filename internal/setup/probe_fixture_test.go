package setup

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	"berthy/internal/setuptest"
)

func TestProbeFixtureIncludesEveryParsedKey(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "facts.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	foundFunc, foundSwitch := false, false
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "ParseFacts" {
			continue
		}
		foundFunc = true
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			s, ok := n.(*ast.SwitchStmt)
			if !ok {
				return true
			}
			id, ok := s.Tag.(*ast.Ident)
			if !ok || id.Name != "key" {
				return true
			}
			foundSwitch = true
			for _, stmt := range s.Body.List {
				for _, expr := range stmt.(*ast.CaseClause).List {
					lit, ok := expr.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					key, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					keys[key] = true
				}
			}
			return false
		})
	}
	if !foundFunc || !foundSwitch || len(keys) == 0 {
		t.Fatal("ParseFacts or its key switch is missing or empty")
	}
	for _, line := range setuptest.NewProbeFacts("p5net").Lines() {
		key, _, ok := strings.Cut(line, "=")
		if ok {
			delete(keys, key)
		}
	}
	for key := range keys {
		t.Errorf("fixture missing wire key %q", key)
	}
}

func TestProbeFixtureDefaultsAndOverrides(t *testing.T) {
	first, second := setuptest.NewProbeFacts("my-network"), setuptest.NewProbeFacts("my-network")
	first["addr"] = []string{"172.31.250.10/24", "192.0.2.4/24"}
	first["os"][0] = "Darwin"
	got := ParseFacts(strings.Join(first.Lines(), "\n"))
	unchanged := ParseFacts(strings.Join(second.Lines(), "\n"))
	if got.OS != "Darwin" || unchanged.OS != "Linux" {
		t.Fatalf("overrides leaked: first %q second %q", got.OS, unchanged.OS)
	}
	if len(got.Addrs) != 2 || got.Addrs[0] != "172.31.250.10" || got.Addrs[1] != "192.0.2.4" {
		t.Fatalf("addresses = %v", got.Addrs)
	}
	if len(unchanged.Addrs) != 1 || unchanged.Addrs[0] != "172.31.250.10" || len(unchanged.HostPrefixes) != 1 || unchanged.HostPrefixes[0].String() != "172.31.250.0/24" || unchanged.NetworkName != "my-network" {
		t.Fatalf("defaults = %+v", unchanged)
	}
	if len(unchanged.NetworkSubnets) != 1 || len(unchanged.IngressSubnets) != 1 {
		t.Fatalf("subnets = %v, %v", unchanged.NetworkSubnets, unchanged.IngressSubnets)
	}
	host, shared, ingress := unchanged.HostPrefixes[0], unchanged.NetworkSubnets[0], unchanged.IngressSubnets[0]
	if host.Overlaps(shared) || host.Overlaps(ingress) || shared.Overlaps(ingress) {
		t.Fatalf("overlapping prefixes: %v %v %v", host, shared, ingress)
	}
}
