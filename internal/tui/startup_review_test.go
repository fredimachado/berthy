package tui

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"berthy/internal/scope"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func reviewPicker(t *testing.T, choices []targetChoice, notices []string, config string) (*startupPicker, *scope.ID) {
	t.Helper()
	selected := new(scope.ID)
	m := newStartupPicker(choices, notices, config, selected)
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
	m, selected := reviewPicker(t, choices, nil, "")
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
	m, selected := reviewPicker(t, choices, nil, "")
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

func TestStartupPickerContextAddInstructionUsesRealFlags(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "operator's config.json")
	choice := targetChoice{id: scope.ID{Project: "remote", Environment: "dev"}, url: "http://127.0.0.1:9000/base"}
	got := remoteInstruction(choice, path)
	want := fmt.Sprintf("remote/dev at http://127.0.0.1:9000/base: not configured; run berthy context add --project remote -e dev --url %s --token-env YOUR_TOKEN_ENV --config %s (replace YOUR_TOKEN_ENV)", quotePickerArg(choice.url), quotePickerArg(path))
	if got != want {
		t.Fatalf("instruction = %q, want %q", got, want)
	}
	binary := filepath.Join(dir, "berthy")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-o", binary, "./cmd/berthy")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	_, args, ok := strings.Cut(got, "run berthy ")
	if !ok {
		t.Fatal("instruction has no command")
	}
	args = strings.TrimSuffix(args, " (replace YOUR_TOKEN_ENV)")
	command := quotePickerArg(binary) + " " + args
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", "& "+command)
	} else {
		cmd = exec.Command("sh", "-c", command)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("context add rejected the instructed command: %v %s", err, out)
	}
}
