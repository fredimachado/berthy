package api

import "testing"

// Client fixtures in slices 3 and 4 will cover these display cases.
func TestMultiRoleDockerNameCompatibility(t *testing.T) {
	managed := true
	old := App{Ref: AppRef{Kind: "image", Name: "old"}, Roles: []Role{{Name: "web"}, {Name: "worker"}}}
	modern := App{Ref: AppRef{Kind: "image", Name: "new"}, Managed: &managed, Roles: []Role{{Name: "web", DockerName: "new-web"}, {Name: "worker", DockerName: "new-worker"}}}
	if got := old.DisplayDockerName(); got != "-" {
		t.Errorf("old Docker name = %q, want -", got)
	}
	if got := modern.DisplayDockerName(); got != "2 services" {
		t.Errorf("modern Docker name = %q, want 2 services", got)
	}
}
