package deploy_test

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"testing"

	"golang.org/x/tools/go/packages"
)

// agentHostCallers is every function of internal/deploy that may still use agentHost, agentHostOr or the exported
// AgentHost, with the number of uses it makes. No package-level declaration may use them. The agent's server serves only the agent's own work: everything else follows placement through roleHost,
// appHost, volumeHost, matchingHosts or soleHost. Each entry that is not the agent's own work names the slice that moves it.
var agentHostCallers = map[string]int{
	// The agent's own work, and the helpers that answer the agent's server.
	"Controller.AgentHost":       1, // the agent's probe helper, host checks and df
	"Controller.agentHostOr":     1,
	"Controller.daemonLogDriver": 1, // the agent daemon's default log driver (R-O2)
	"Controller.placedHost":      1, // Anywhere is the agent's server
	"Controller.soleHost":        1, // a cluster of one server (plan section 2.7)

	// Slice 4c part 2: pulls on every matching Host, prune per node, claim absence on every Host.
	"Controller.absentClaims":              2,
	"Controller.destroyFor":                1,
	"Controller.ensureReference":           1,
	"Controller.imageDrift":                1,
	"Controller.inventories":               1,
	"Controller.prepare":                   1,
	"Controller.prunableHooks":             1,
	"Controller.pruneNowWithForeign":       1,
	"Controller.removeContainersAndImages": 1,

	// Slice 4d: Compose, its networks and volumes on appHost; an image app's volumes on volumeHost; handoff on soleHost.
	"Controller.GuardSecret":            3,
	"Controller.HandoffVolumeIntact":    1,
	"Controller.PurgeHandoff":           1,
	"Controller.cleanRestore":           1,
	"Controller.composeDownWithTargets": 2,
	"Controller.composeExecTarget":      1,
	"Controller.composeExpectations":    1,
	"Controller.composePins":            1,
	"Controller.composePlanIn":          2,
	"Controller.composeReady":           1,
	"Controller.composeRestartFailure":  1,
	"Controller.composeWorkloads":       1,
	"Controller.existingVolumes":        1,
	"Controller.handoffOverride":        1,
	"Controller.handoffVolumes":         1,
	"Controller.observeCompose":         1,
	"Controller.projectNetworks":        1,
	"Controller.removalCompose":         2,
	"Controller.removeVolume":           1,
	"Controller.restoreJob":             1,
	"Controller.runCompose":             1,
	"Controller.runComposeCommand":      1,
	"Controller.waitContainersGone":     1,
}

// packageLevel names the uses in a package-level declaration, such as a var set to a method expression, which no function
// declaration contains: the allowlist never names it.
const packageLevel = "package-level declaration"

// agentHostCalls is the number of uses of (*Controller).agentHost, agentHostOr and AgentHost in each declaration of the
// package's non-test files: a function by "Receiver.Function" or "Function", any other declaration as packageLevel.
func agentHostCalls(t *testing.T, pkg *packages.Package) map[string]int {
	t.Helper()
	named := pkg.Types.Scope().Lookup("Controller").Type()
	targets := map[types.Object]bool{}
	for _, name := range []string{"agentHost", "agentHostOr", "AgentHost"} {
		m, _, _ := types.LookupFieldOrMethod(types.NewPointer(named), false, pkg.Types, name)
		if fn, ok := m.(*types.Func); !ok || fn.Type().(*types.Signature).Recv() == nil {
			t.Fatalf("*Controller has no method %s", name)
		}
		targets[m] = true
	}
	calls := map[string]int{}
	for _, f := range pkg.Syntax {
		for _, decl := range f.Decls {
			name := packageLevel
			fn, ok := decl.(*ast.FuncDecl)
			if ok {
				name = fn.Name.Name
			}
			if ok && fn.Recv != nil && len(fn.Recv.List) == 1 {
				recv := fn.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if id, ok := recv.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			}
			// Every selection counts: a call, a method value and a method expression.
			ast.Inspect(decl, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if s := pkg.TypesInfo.Selections[sel]; s != nil && targets[s.Obj()] {
						calls[name]++
					}
				}
				return true
			})
		}
	}
	return calls
}

// The agent's server serves only the agent's own work. Every use of agentHost, agentHostOr and AgentHost is in a function
// the allowlist names, as often as it says; a new caller, or a new use in a listed one, fails until it is placed or
// listed. A package-level use always fails: a var holding the method would let any function call it unlisted.
func TestAgentHostServesOnlyTheAgentsOwnWork(t *testing.T) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	loaded, err := packages.Load(cfg, "kedgr/internal/deploy")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(loaded) != 0 || len(loaded) != 1 {
		t.Fatal("loading internal/deploy failed")
	}
	got := agentHostCalls(t, loaded[0])
	if n := got[packageLevel]; n > 0 {
		t.Errorf("a package-level declaration uses agentHost, agentHostOr or AgentHost %d times: call it from a listed function", n)
		delete(got, packageLevel)
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if got[name] != agentHostCallers[name] {
			t.Errorf("%s uses agentHost, agentHostOr or AgentHost %d times, the allowlist %d: follow placement, or list it with the slice that moves it", name, got[name], agentHostCallers[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(agentHostCallers)) {
		if got[name] == 0 {
			t.Errorf("%s is allowed to call agentHost but no longer does: remove it from the allowlist", name)
		}
	}
}
