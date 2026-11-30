package tui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"berthy/internal/agentclient"
	"berthy/internal/scope"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func reviewPicker(t *testing.T, choices []targetChoice, notices []string) (*startupPicker, *scope.ID) {
	t.Helper()
	selected := new(scope.ID)
	m := newStartupPicker(choices, notices, selected)
	m.Init()
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	return m, selected
}

func TestStartupPickerKeepsSelectionVisibleWithManyNotices(t *testing.T) {
	choices := []targetChoice{
		{id: scope.ID{Project: "demo", Environment: "prod"}, url: "http://agent", configured: true},
		{id: scope.ID{Project: "shop", Environment: "prod"}, url: "http://agent", configured: true},
	}
	for i := range 12 {
		choices = append(choices, targetChoice{id: scope.ID{Project: fmt.Sprintf("remote%02d", i), Environment: "dev"}, url: "http://agent"})
	}
	m, selected := reviewPicker(t, choices, nil)
	for _, want := range []scope.ID{choices[0].id, choices[1].id} {
		view := ansi.Strip(m.View().Content)
		if len(strings.Split(view, "\n")) > 24 || !strings.Contains(view, want.String()) || *selected != want {
			t.Fatalf("selection %v is not visible in 80x24: %q", *selected, view)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	var views strings.Builder
	for range 48 {
		view := ansi.Strip(m.View().Content)
		if !strings.Contains(view, selected.String()) {
			t.Fatalf("selection disappeared while paging: %q", view)
		}
		views.WriteString(view)
		m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	for i := range 12 {
		if name := fmt.Sprintf("remote%02d/dev", i); !strings.Contains(views.String(), name) {
			t.Errorf("notice %s was unreachable", name)
		}
	}
}

func TestStartupPickerFilterDoesNotDismiss(t *testing.T) {
	choices := []targetChoice{
		{id: scope.ID{Project: "demo", Environment: "prod"}, url: "http://agent", configured: true},
		{id: scope.ID{Project: "qa", Environment: "prod"}, url: "http://agent", configured: true},
	}
	m, selected := reviewPicker(t, choices, nil)
	for _, key := range []tea.KeyPressMsg{{Code: '/', Text: "/"}, {Code: 'q', Text: "q"}, {Code: 'a', Text: "a"}, {Code: tea.KeyEscape}} {
		m.Update(key)
		if m.dismissed || m.interrupted {
			t.Fatalf("filter key %v dismissed the picker", key)
		}
	}
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "qa/prod") || strings.Contains(view, "demo/prod") {
		t.Errorf("filter view = %q", view)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if *selected != choices[1].id {
		t.Errorf("filter selected %v, want %v", *selected, choices[1].id)
	}
	m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	if !m.dismissed {
		t.Error("q outside filtering did not dismiss")
	}
}

func TestStartupPickerNoticeForUnconfiguredPair(t *testing.T) {
	choices := []targetChoice{
		{id: scope.ID{Project: "shop", Environment: "prod"}, url: "http://agent/a", configured: true},
		{id: scope.ID{Project: "remote", Environment: "dev"}, url: "http://agent/a"},
	}
	m, _ := reviewPicker(t, choices, nil)
	want := "remote/dev at http://agent/a: not configured; add it with berthy context add"
	if len(m.noticeText) != 1 || m.noticeText[0] != want {
		t.Fatalf("notice = %q, want %q", m.noticeText, want)
	}
}

func TestStartupPickerNoticeForPairConfiguredOnAnotherAgent(t *testing.T) {
	t.Setenv("UI_DEMO_TOKEN", "")
	t.Setenv("UI_SHOP_TOKEN", "shop-secret-token")
	t.Setenv("UI_REMOTE_TOKEN", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `["demo/prod","shop/prod","remote/dev"]`)
	}))
	defer server.Close()
	config := agentclient.Config{Projects: map[string]agentclient.Project{
		"demo":   {Environments: map[string]agentclient.Environment{"prod": {URL: server.URL + "/a", TokenEnv: "UI_DEMO_TOKEN"}}},
		"shop":   {Environments: map[string]agentclient.Environment{"prod": {URL: server.URL + "/a", TokenEnv: "UI_SHOP_TOKEN"}}},
		"remote": {Environments: map[string]agentclient.Environment{"dev": {URL: server.URL + "/b", TokenEnv: "UI_REMOTE_TOKEN"}}},
	}}
	path := filepath.Join(t.TempDir(), "O’Brien config.json")
	if err := agentclient.WriteConfig(path, config); err != nil {
		t.Fatal(err)
	}
	choices, notices, err := discoverChoices(context.Background(), path, startupChoices(config, "", ""), "", "")
	if err != nil {
		t.Fatal(err)
	}
	m, _ := reviewPicker(t, choices, notices)
	want := "remote/dev at " + server.URL + "/a: not configured here; this config uses " + server.URL + "/b for it"
	found := false
	for _, notice := range m.noticeText {
		if notice == want {
			found = true
		}
		if strings.Contains(notice, "shop-secret-token") || strings.Contains(notice, "UI_SHOP_TOKEN") || strings.Contains(notice, "O’Brien") {
			t.Fatalf("notice exposed credential: %s", notice)
		}
	}
	if !found {
		t.Fatalf("notices = %q, want %q", m.noticeText, want)
	}
}
