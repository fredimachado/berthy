package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/apps"):
			_ = json.NewEncoder(w).Encode(apps)
		case strings.HasSuffix(r.URL.Path, "/lock"):
			_, _ = w.Write([]byte(`{"locked":false}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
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
	if view := plain(m); !regexp.MustCompile(`(?m)│ ▌\s+zeta\s+image`).MatchString(view) {
		t.Errorf("toggle lost highlight: %s", view)
	}
	keys(m, "a")
	if view := plain(m); !regexp.MustCompile(`(?m)│ ▌\s+zeta\s+image`).MatchString(view) {
		t.Errorf("toggle back lost highlight: %s", view)
	}
	keys(m, "/", "a", "d", "o", "p", "t", "e", "d", "enter")
	if view := plain(m); !strings.Contains(view, "zeta") || strings.Contains(view, "database") {
		t.Errorf("Docker filter: %s", view)
	}
	keys(m, "esc")
	keys(m, "/", "d", "a", "t", "a", "b", "a", "s", "e", "enter")
	keys(m, "enter")
	view = plain(m)
	if !strings.Contains(view, "Apps → database") || !strings.Contains(view, "Docker name: custom-project") {
		t.Fatalf("filtered Compose detail: %s", view)
	}
	keys(m, "esc", "esc", "down")
	if view = plain(m); !regexp.MustCompile(`(?m)│ ▌\s+zeta\s+image`).MatchString(view) {
		t.Fatalf("highlight before refresh: %s", view)
	}
	apps = append(apps, api.App{Ref: api.AppRef{Kind: "image", Name: "alpha"}, Managed: &yes, AppKey: "alpha", DockerName: "new-service"})
	m.status.spinning = true // The test drives network commands, not animation ticks.
	_, cmd := m.Update(keypress("r"))
	if cmd == nil {
		t.Fatal("refresh returned no command")
	}
	var drive func(tea.Cmd)
	drive = func(c tea.Cmd) {
		if c == nil {
			return
		}
		msg := c()
		if batch := expandCmds(msg); batch != nil {
			for _, child := range batch {
				drive(child)
			}
			return
		}
		if msg != nil {
			m.Update(msg)
		}
	}
	drive(cmd)
	view = plain(m)
	if !strings.Contains(view, "alpha") || !strings.Contains(view, "3 apps") {
		t.Errorf("refresh: %s", view)
	}
	if !regexp.MustCompile(`(?m)│ ▌\s+zeta\s+image`).MatchString(view) {
		t.Fatalf("highlight after refresh: %s", view)
	}
	keys(m, "enter")
	if view = plain(m); !strings.Contains(view, "Apps → zeta") || !strings.Contains(view, "zeta  image") {
		t.Fatalf("detail after refresh: %s", view)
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
func TestSharedInventoryScope(t *testing.T) {
	yes, no := true, false
	apps := []api.App{{Ref: api.AppRef{Kind: "image", Name: "managed"}, Managed: &yes}, {Ref: api.AppRef{Kind: "swarm", Name: "foreign"}, Managed: &no}}
	for _, tc := range []struct {
		name string
		run  func(*testing.T, *Model)
	}{
		{"default", func(t *testing.T, m *Model) {
			keys(m, "2")
			v := plain(m)
			if !strings.Contains(v, "Logs · managed") || strings.Contains(v, "foreign") {
				t.Fatal(v)
			}
		}},
		{"apps to logs", func(t *testing.T, m *Model) {
			keys(m, "a", "2")
			v := plain(m)
			if !strings.Contains(v, "Logs · all") || !strings.Contains(v, "foreign") {
				t.Fatal(v)
			}
		}},
		{"logs to apps", func(t *testing.T, m *Model) {
			keys(m, "a", "2", "down", "a", "a")
			if item, ok := m.logs.selectedItem(); !ok || item.name != "managed" {
				t.Fatalf("picker lost selection when expanding: %+v", item)
			}
			keys(m, "a")
			if item, ok := m.logs.selectedItem(); !ok || item.name != "managed" {
				t.Fatalf("picker lost selection: %+v", item)
			}
			keys(m, "1")
			v := plain(m)
			if !strings.Contains(v, "Apps · managed") || strings.Contains(v, "foreign") {
				t.Fatal(v)
			}
		}},
		{"apps detail", func(t *testing.T, m *Model) {
			keys(m, "enter")
			if view := plain(m); !strings.Contains(view, "Apps → managed") {
				t.Fatal(view)
			}
			keys(m, "a", "esc")
			if view := plain(m); !strings.Contains(view, "Apps · managed") || strings.Contains(view, "foreign") {
				t.Fatal(view)
			}
		}},
		{"open logs", func(t *testing.T, m *Model) {
			keys(m, "2", "enter")
			if view := plain(m); !strings.Contains(view, "Logs → managed") {
				t.Fatal(view)
			}
			keys(m, "a", "esc")
			if view := plain(m); !strings.Contains(view, "Logs · managed") || strings.Contains(view, "foreign") {
				t.Fatal(view)
			}
		}},
		{"typing", func(t *testing.T, m *Model) {
			keys(m, "2", "/", "a")
			v := plain(m)
			if !strings.Contains(v, "Logs · managed") || m.logs.picker.FilterValue() != "a" {
				t.Fatal(v)
			}
		}},
		{"refresh", func(t *testing.T, m *Model) {
			keys(m, "a")
			refreshed := []api.App{apps[0], {Ref: api.AppRef{Kind: "swarm", Name: "replacement"}, Managed: &no}}
			send(m, appsMsg{apps: refreshed})
			keys(m, "2")
			if v := plain(m); !strings.Contains(v, "Logs · all") || !strings.Contains(v, "replacement") || strings.Contains(v, "foreign") {
				t.Fatal(v)
			}
			keys(m, "1")
			if v := plain(m); !strings.Contains(v, "Apps · all") || !strings.Contains(v, "replacement") || strings.Contains(v, "foreign") {
				t.Fatal(v)
			}
		}},
		{"legacy", func(t *testing.T, m *Model) {
			legacy := []api.App{{Ref: api.AppRef{Kind: "swarm", Name: "old-service"}}}
			send(m, appsMsg{apps: legacy})
			if v := plain(m); !strings.Contains(v, "Apps · all") || !strings.Contains(v, "old-service") {
				t.Fatal(v)
			}
			keys(m, "2")
			if v := plain(m); !strings.Contains(v, "Logs · all") || !strings.Contains(v, "old-service") {
				t.Fatal(v)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { m := newTestModel(t, 120, 40); send(m, appsMsg{apps: apps}); tc.run(t, m) })
	}
}

// deliverPickerCommands drives the list's filter commands through the dashboard.
func deliverPickerCommands(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch := expandCmds(msg); batch != nil {
		for _, child := range batch {
			deliverPickerCommands(m, child)
		}
		return
	}
	if _, ok := msg.(logsPickerMsg); ok {
		_, next := m.Update(msg)
		deliverPickerCommands(m, next)
	}
}

func TestLogsPickerFilterOpensMatch(t *testing.T) {
	m := newTestModel(t, 120, 40)
	m.logs.picker.FilterInput.SetVirtualCursor(false)
	send(m, appsMsg{apps: []api.App{{Ref: api.AppRef{Kind: "image", Name: "alpha"}}, {Ref: api.AppRef{Kind: "image", Name: "beta"}}}})
	for _, k := range []string{"2", "/", "b", "e", "t", "a", "enter"} {
		_, cmd := m.Update(keypress(k))
		deliverPickerCommands(m, cmd)
	}
	m.Update(keypress("enter"))
	if m.logs.app != "beta" {
		t.Fatalf("opened %q, want beta", m.logs.app)
	}
}

func TestLogsPickerScopeClampsSelection(t *testing.T) {
	m := newTestModel(t, 120, 40)
	yes, no := true, false
	send(m, appsMsg{apps: []api.App{{Ref: api.AppRef{Kind: "image", Name: "alpha"}, Managed: &yes}, {Ref: api.AppRef{Kind: "swarm", Name: "zulu"}, Managed: &no}}})
	keys(m, "2", "a", "down", "a", "enter")
	if m.logs.app != "alpha" {
		t.Fatalf("opened %q, want alpha", m.logs.app)
	}
}

func TestLogsPickerFilteredScopePagination(t *testing.T) {
	m := newTestModel(t, 80, 14)
	m.logs.picker.FilterInput.SetVirtualCursor(false)
	yes, no := true, false
	apps := []api.App{{Ref: api.AppRef{Kind: "swarm", Name: "aaa-other"}, Managed: &no}, {Ref: api.AppRef{Kind: "image", Name: "match-00"}, Managed: &yes}}
	for i := 1; i <= 12; i++ {
		apps = append(apps, api.App{Ref: api.AppRef{Kind: "swarm", Name: fmt.Sprintf("match-%02d", i)}, Managed: &no})
	}
	send(m, appsMsg{apps: apps})
	for _, k := range []string{"2", "/", "m", "a", "t", "c", "h", "enter", "a"} {
		_, cmd := m.Update(keypress(k))
		deliverPickerCommands(m, cmd)
	}
	for _, item := range m.logs.picker.VisibleItems() {
		if item.FilterValue() == "aaa-other" {
			t.Fatal("nonmatching workload appeared after toggle")
		}
	}
	if got := m.logs.picker.FilterValue(); got != "match" {
		t.Fatalf("filter = %q, want match", got)
	}
	perPage := m.logs.picker.Paginator.PerPage
	if perPage >= len(apps) {
		t.Fatalf("fixture needs multiple pages, got %d per page", perPage)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m.Update(keypress("enter"))
	want := fmt.Sprintf("match-%02d", perPage)
	if m.logs.app != want {
		t.Fatalf("opened %q, want %q on page two", m.logs.app, want)
	}
}
