package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"berthy/internal/agentclient"
	"berthy/internal/scope"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
)

type targetChoice struct {
	id         scope.ID
	url        string
	configured bool
}

func startupChoices(c agentclient.Config, project, env string) []targetChoice {
	var choices []targetChoice
	for _, id := range c.SortedIDs() {
		if !scope.ValidProject(id.Project) || !scope.ValidEnvironment(id.Environment) || id.CheckLength() != nil {
			continue
		}
		if (project != "" && id.Project != project) || (env != "" && id.Environment != env) {
			continue
		}
		entry := c.Projects[id.Project].Environments[id.Environment]
		u, err := agentclient.ParseAgentURL(entry.URL)
		url := "<invalid URL>"
		if err == nil {
			url = u.String()
		}
		choices = append(choices, targetChoice{id: id, url: url, configured: true})
	}
	return choices
}

func mergeHostedChoices(choices []targetChoice, url string, ids []scope.ID) []targetChoice {
	for _, id := range ids {
		found := false
		for _, choice := range choices {
			if choice.url == url && choice.id == id {
				found = true
				break
			}
		}
		if !found {
			choices = append(choices, targetChoice{id: id, url: url})
		}
	}
	return choices
}

func discoveryNotice(err error) string {
	if errors.Is(err, agentclient.ErrListingUnavailable) {
		return "Hosted listing unavailable; showing configured contexts."
	}
	return err.Error()
}

func chooseContext(ctx context.Context, path string, choices []targetChoice, stdin io.Reader, stdout io.Writer) (scope.ID, bool, error) {
	return chooseFilteredContext(ctx, path, choices, "", "", stdin, stdout)
}

func chooseFilteredContext(ctx context.Context, path string, choices []targetChoice, project, env string, stdin io.Reader, stdout io.Writer) (scope.ID, bool, error) {
	choices, notices, err := discoverChoices(ctx, path, choices, project, env)
	if err != nil {
		return scope.ID{}, false, err
	}
	var options []huh.Option[scope.ID]
	for _, choice := range choices {
		if choice.configured {
			options = append(options, huh.NewOption(choice.id.String()+" at "+choice.url, choice.id))
		} else {
			notices = append(notices, fmt.Sprintf("%s at %s: not configured; run berthy context add --project %s -e %s", choice.id, choice.url, choice.id.Project, choice.id.Environment))
		}
	}
	if len(options) == 0 {
		return scope.ID{}, false, nil
	}
	var selected scope.ID
	field := huh.NewSelect[scope.ID]().Title("Choose a context").Description(strings.Join(notices, "\n")).Options(options...).Value(&selected)
	form := huh.NewForm(huh.NewGroup(field)).WithShowHelp(true)
	form.SubmitCmd = tea.Quit
	form.CancelCmd = tea.Quit
	model := &startupPicker{form: form}
	_, err = tea.NewProgram(model, tea.WithContext(ctx), tea.WithoutSignalHandler(), tea.WithInput(stdin), tea.WithOutput(stdout)).Run()
	if model.interrupted {
		return scope.ID{}, false, context.Canceled
	}
	if model.dismissed {
		return scope.ID{}, false, nil
	}
	if err != nil {
		return scope.ID{}, false, err
	}
	return selected, true, nil
}

func discoverChoices(ctx context.Context, path string, choices []targetChoice, project, env string) ([]targetChoice, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	var urls []string
	groups := map[string][]scope.ID{}
	for _, choice := range choices {
		if _, err := agentclient.ParseAgentURL(choice.url); err != nil {
			continue
		}
		if _, ok := groups[choice.url]; !ok {
			urls = append(urls, choice.url)
		}
		groups[choice.url] = append(groups[choice.url], choice.id)
	}
	client := agentclient.NewHTTPClient()
	defer client.CloseIdleConnections()
	var notices []string
	for _, url := range urls {
		ids, err := agentclient.HostedEnvironments(ctx, client, path, groups[url])
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			notices = append(notices, url+": "+discoveryNotice(err))
			continue
		}
		var filtered []scope.ID
		for _, id := range ids {
			if (project == "" || id.Project == project) && (env == "" || id.Environment == env) {
				filtered = append(filtered, id)
			}
		}
		choices = mergeHostedChoices(choices, url, filtered)
	}
	return choices, notices, nil
}

type startupPicker struct {
	form                   *huh.Form
	dismissed, interrupted bool
}

func (m *startupPicker) Init() tea.Cmd { return m.form.Init() }
func (m *startupPicker) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "ctrl+c":
			m.interrupted = true
			return m, tea.Quit
		case "esc", "q":
			m.dismissed = true
			return m, tea.Quit
		}
	}
	_, cmd := m.form.Update(msg)
	return m, cmd
}
func (m *startupPicker) View() tea.View { return tea.NewView(m.form.View()) }
