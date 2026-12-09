package deploy

import (
	"testing"

	"kedgr/internal/manifest"
)

// A command hook or a migration has no role and runs where the app's placement says, even when every role names its own
// server (F3). An app placement no server meets is refused by the plan and by the deploy before any change, whichever of
// them the app has: a pre-deploy hook, only a post-deploy hook, or migrations.
func TestTheAppsOwnPlacementIsCheckedForItsCommands(t *testing.T) {
	const refuse = "app web: no ready, active server matches its placement"
	for _, tc := range []struct {
		name string
		add  func(*manifest.App)
	}{
		{"a pre-deploy hook", func(a *manifest.App) { a.Hooks.PreDeploy = []manifest.Hook{{Run: []string{"true"}}} }},
		{"only a post-deploy hook", func(a *manifest.App) { a.Hooks.PostDeploy = []manifest.Hook{{Run: []string{"true"}}} }},
		{"migrations", func(a *manifest.App) {
			a.Migrations = &manifest.Migrations{Version: []string{"version"}, Apply: []string{"apply"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := placedManifest(onLabels(map[string]string{"tier": "gpu"}), true)
			app := m.Apps["web"]
			role := app.Roles["web"]
			role.Placement = onServer("b")
			app.Roles["web"] = role
			tc.add(&app)
			m.Apps["web"] = app
			c, e, _ := placementCluster(t)
			state, opErr, planErr := deployPlaced(t, c, "refused", m)
			if planErr == nil || planErr.Error() != refuse {
				t.Errorf("plan: %v, want %q", planErr, refuse)
			}
			if state != "failed" || opErr != refuse {
				t.Errorf("deploy %s %q, want failed %q", state, opErr, refuse)
			}
			if got := e.changes(); len(got) != 0 {
				t.Errorf("the refused deploy made changes: %q", got)
			}
		})
	}
	// Without commands the app's own placement places nothing, so the roles' servers decide.
	c, _, _ := placementCluster(t)
	m := placedManifest(onLabels(map[string]string{"tier": "gpu"}), true)
	role := m.Apps["web"].Roles["web"]
	role.Placement = onServer("b")
	m.Apps["web"].Roles["web"] = role
	if state, opErr, planErr := deployPlaced(t, c, "placed", m); planErr != nil || state != "succeeded" {
		t.Fatalf("plan %v, deploy %s %q", planErr, state, opErr)
	}
}
