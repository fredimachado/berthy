package tui

import (
	"regexp"
	"strings"
	"testing"

	"berthy/internal/api"
)

func TestAppsWideLayoutKeepsVisibleAppKey(t *testing.T) {
	managed := true
	app := api.App{Ref: api.AppRef{Kind: "image", Name: "logs64-shop-stage"}, Managed: &managed, AppKey: "logs64-shop-stage", DockerName: "shop-stage-logs64-shop-stage-main-service-name", Roles: []api.Role{{Name: "main"}}}
	m := newTestModel(t, 120, 40)
	send(m, appsMsg{apps: []api.App{app}})
	screen := plain(m)
	if !strings.Contains(screen, "logs64-shop-stage") {
		t.Errorf("app key is truncated:\n%s", screen)
	}
	if strings.Contains(screen, app.DockerName) {
		t.Errorf("long Docker name should be truncated to fit the key:\n%s", screen)
	}
	borderIntact(t, "wide Apps table", screen, 120, 40)
}

func TestAppsWideLayoutRecalculatesForShownRows(t *testing.T) {
	yes, no := true, false
	short := api.App{Ref: api.AppRef{Kind: "image", Name: "web"}, Managed: &yes, AppKey: "web", Roles: []api.Role{{Name: "main"}}}
	long := api.App{Ref: api.AppRef{Kind: "swarm", Name: "logs64-shop-stage"}, Managed: &no, DockerName: "logs64-shop-stage", Roles: []api.Role{{Name: "main"}}}
	m := newTestModel(t, 120, 40)
	send(m, appsMsg{apps: []api.App{short, long}})
	if strings.Contains(plain(m), long.Ref.Name) {
		t.Fatal("unmanaged row visible before toggle")
	}
	keys(m, "a")
	if view := plain(m); !regexp.MustCompile(`(?m)│ [▌ ]\s+` + regexp.QuoteMeta(long.Ref.Name) + `\s+swarm\b`).MatchString(view) {
		t.Errorf("scope toggle clipped App cell:\n%s", view)
	}
	longer := long
	longer.Ref.Name = "newly-refreshed-managed-app"
	longer.AppKey = longer.Ref.Name
	longer.Managed = &yes
	send(m, appsMsg{apps: []api.App{short, longer}})
	if view := plain(m); !strings.Contains(view, longer.AppKey) {
		t.Errorf("refresh clipped key:\n%s", view)
	}
}

func TestAppsWideLayoutCapsLongNames(t *testing.T) {
	yes := true
	app := api.App{Ref: api.AppRef{Kind: "image", Name: strings.Repeat("a", 120)}, Managed: &yes, AppKey: strings.Repeat("a", 120), Roles: []api.Role{{Name: "main"}}}
	m := newTestModel(t, 120, 40)
	send(m, appsMsg{apps: []api.App{app}})
	screen := plain(m)
	for _, label := range []string{"Roles", "Docker name", "Replicas", "Health", "Version", "Backup"} {
		if !strings.Contains(screen, label) {
			t.Errorf("missing %q after long key:\n%s", label, screen)
		}
	}
	borderIntact(t, "long Apps key", screen, 120, 40)
}

func TestAppsWideLayoutKeepsRoleBeforeDockerName(t *testing.T) {
	yes := true
	app := api.App{Ref: api.AppRef{Kind: "image", Name: "api"}, Managed: &yes, AppKey: "api", DockerName: "very-long-docker-service-name-that-will-be-truncated", Roles: []api.Role{{Name: "background-worker-role"}}}
	m := newTestModel(t, 120, 40)
	send(m, appsMsg{apps: []api.App{app}})
	view := plain(m)
	if !strings.Contains(view, "background-worker-role") {
		t.Errorf("role clipped while Docker name has room: %s", view)
	}
	if strings.Contains(view, app.DockerName) {
		t.Errorf("long Docker name should be clipped: %s", view)
	}
	borderIntact(t, "role before Docker name", view, 120, 40)
}
