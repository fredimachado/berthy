package tui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"berthy/internal/agentclient"
	"berthy/internal/api"
	tea "charm.land/bubbletea/v2"
)

func TestAppsScopeToggleAndRefresh(t *testing.T) {
	yes, no := true, false
	apps := []api.App{{Ref: api.AppRef{Kind: "image", Name: "zeta"}, Managed: &yes, AppKey: "zeta", DockerName: "adopted-service"}, {Ref: api.AppRef{Kind: "compose", Name: "custom-project"}, Managed: &yes, AppKey: "database", DockerName: "custom-project"}, {Ref: api.AppRef{Kind: "swarm", Name: "foreign"}, Managed: &no, DockerName: "foreign"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(apps) }))
	defer srv.Close()
	base, _ := url.Parse(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := NewModel(newClient(ctx, &agentclient.Target{Project: "demo", Env: "prod", Base: base, Prefix: "/v1/projects/demo/environments/prod/", Token: "test"}), "prod", func() time.Time { return testNow })
	m.noAnim = true
	send(m, tea.WindowSizeMsg{Width: 120, Height: 40}, appsMsg{apps: apps})
	view := plain(m)
	if !strings.Contains(view, "Apps · managed") || strings.Contains(view, "foreign") || !strings.Contains(view, "database") {
		t.Errorf("default: %s", view)
	}
	keys(m, "a")
	view = plain(m)
	if !strings.Contains(view, "Apps · all") || !strings.Contains(view, "foreign") {
		t.Errorf("all: %s", view)
	}
	keys(m, "a", "down", "a")
	if selected, _ := m.apps.selected(); selected.Ref.Name != "zeta" {
		t.Errorf("toggle lost selection: %+v", selected)
	}
	keys(m, "a")
	if selected, _ := m.apps.selected(); selected.Ref.Name != "zeta" {
		t.Errorf("toggle back lost selection: %+v", selected)
	}
	keys(m, "/", "a", "d", "o", "p", "t", "e", "d", "enter")
	if view := plain(m); !strings.Contains(view, "zeta") || strings.Contains(view, "database") {
		t.Errorf("Docker filter: %s", view)
	}
	keys(m, "esc")
	keys(m, "/", "d", "a", "t", "a", "b", "a", "s", "e", "enter")
	if !strings.Contains(plain(m), "database") || strings.Contains(plain(m), "zeta") {
		t.Errorf("filter: %s", plain(m))
	}
	keys(m, "esc", "down")
	selected, _ := m.apps.selected()
	if selected.Ref.Name != "zeta" {
		t.Fatalf("selected %+v", selected)
	}
	apps = append(apps, api.App{Ref: api.AppRef{Kind: "image", Name: "alpha"}, Managed: &yes, AppKey: "alpha", DockerName: "new-service"})
	_, cmd := m.Update(keypress("r"))
	if cmd == nil {
		t.Fatal("refresh returned no command")
	}
	outer := expandCmds(cmd())
	if len(outer) == 0 {
		t.Fatal("refresh batch missing")
	}
	inner := expandCmds(outer[0]())
	if len(inner) == 0 {
		t.Fatal("apps fetch missing")
	}
	msg := inner[0]()
	if _, ok := msg.(appsMsg); !ok {
		t.Fatalf("apps fetch: %T", msg)
	}
	m.Update(msg)
	view = plain(m)
	if !strings.Contains(view, "alpha") || !strings.Contains(view, "3 apps") {
		t.Errorf("refresh: %s", view)
	}
	keys(m, "enter")
	if m.detail == nil || m.detail.app.Ref.Name != "zeta" {
		t.Fatalf("selection after refresh: %+v", m.detail)
	}
}

func TestAppsScopeLegacyAndUnmanagedOnly(t *testing.T) {
	no := false
	for _, tc := range []struct {
		name        string
		apps        []api.App
		title, text string
	}{{"legacy", []api.App{{Ref: api.AppRef{Kind: "swarm", Name: "old-service"}}}, "Apps · all", "old-service"}, {"unmanaged", []api.App{{Ref: api.AppRef{Kind: "swarm", Name: "foreign"}, Managed: &no}}, "Apps · managed", "No managed apps"}} {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestModel(t, 120, 40)
			send(m, appsMsg{apps: tc.apps})
			got := plain(m)
			if !strings.Contains(got, tc.title) || !strings.Contains(got, tc.text) {
				t.Errorf("view: %s", got)
			}
		})
	}
}

func TestAppsDetailShowsEveryDockerNameAt80Columns(t *testing.T) {
	yes := true
	first := "service-" + strings.Repeat("a", 90) + "-end"
	second := "second-worker-service"
	app := api.App{Ref: api.AppRef{Kind: "image", Name: "api"}, Managed: &yes, AppKey: "api", Roles: []api.Role{{Name: "web", DockerName: first}, {Name: "worker", DockerName: second}}}
	m := newTestModel(t, 80, 24)
	send(m, appsMsg{apps: []api.App{app}})
	keys(m, "enter")
	var all strings.Builder
	for i := 0; i < 35; i++ {
		view := plain(m)
		borderIntact(t, "detail", view, 80, 24)
		all.WriteString(strings.ReplaceAll(strings.Join(strings.Fields(view), ""), "│", ""))
		keys(m, "down")
	}
	if !strings.Contains(all.String(), first) || !strings.Contains(all.String(), second) {
		t.Errorf("Docker names not reachable: %s", all.String())
	}
}

func TestComposeDisplayKeyKeepsActionTarget(t *testing.T) {
	m, agent := actionModel(t, 120, 40)
	yes := true
	app := api.App{Ref: api.AppRef{Kind: "compose", Name: "custom-project"}, Managed: &yes, AppKey: "database", DockerName: "custom-project"}
	send(m, appsMsg{apps: []api.App{app}})
	if !strings.Contains(plain(m), "database") {
		t.Fatalf("missing displayed key: %s", plain(m))
	}
	_, cmd := m.Update(keypress("enter"))
	batch := expandCmds(cmd())
	if len(batch) == 0 {
		t.Fatal("history command missing")
	}
	batch[0]()
	keys(m, "esc")
	_, cmd = m.Update(keypress("R"))
	batch = expandCmds(cmd())
	if len(batch) < 2 {
		t.Fatal("restart plan command missing")
	}
	batch[1]()
	var history, preview bool
	for _, r := range agent.requests() {
		if r.path == "history/custom-project" {
			history = true
		}
		if r.path == "restart" && r.body["dry_run"] == true && r.body["app"] == "custom-project" {
			preview = true
		}
	}
	if !history || !preview {
		t.Fatalf("canonical requests: %+v", agent.requests())
	}
}

func TestComposeDetailWrapsDockerNameAt80Columns(t *testing.T) {
	yes := true
	name := "project-" + strings.Repeat("c", 90) + "-end"
	app := api.App{Ref: api.AppRef{Kind: "compose", Name: name}, Managed: &yes, AppKey: "database", DockerName: name}
	m := newTestModel(t, 80, 24)
	send(m, appsMsg{apps: []api.App{app}})
	keys(m, "enter")
	var all strings.Builder
	for i := 0; i < 20; i++ {
		view := plain(m)
		borderIntact(t, "compose detail", view, 80, 24)
		all.WriteString(strings.ReplaceAll(strings.Join(strings.Fields(view), ""), "│", ""))
		keys(m, "down")
	}
	if !strings.Contains(all.String(), name) {
		t.Errorf("Compose name not reachable: %s", all.String())
	}
}

func TestAppsFilterByRoleDockerNameOpensDetail(t *testing.T) {
	yes := true
	app := api.App{Ref: api.AppRef{Kind: "image", Name: "web"}, Managed: &yes, AppKey: "web", Roles: []api.Role{{Name: "main", DockerName: "demo-prod-web-main"}, {Name: "worker", DockerName: "demo-prod-web-worker"}}}
	m := newTestModel(t, 120, 40)
	send(m, appsMsg{apps: []api.App{app}})
	keys(m, "/")
	for _, r := range "demo-prod-web-worker" {
		keys(m, string(r))
	}
	keys(m, "enter", "enter")
	view := plain(m)
	if !strings.Contains(view, "Apps → web") || !strings.Contains(view, "demo-prod-web-worker") {
		t.Errorf("worker service filter did not open web details:\n%s", view)
	}
}

func TestAppsUnmanagedOnlyToggleOpensBeforeRender(t *testing.T) {
	no := false
	m := newTestModel(t, 120, 40)
	send(m, appsMsg{apps: []api.App{{Ref: api.AppRef{Kind: "swarm", Name: "foreign"}, Managed: &no, DockerName: "foreign"}}})
	keys(m, "a", "enter")
	if view := plain(m); !strings.Contains(view, "Apps → foreign") {
		t.Errorf("unmanaged detail not opened:\n%s", view)
	}
}
