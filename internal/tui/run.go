// Package tui is "berthy ui": a full-screen terminal interface over the agent API. It reads what the CLI reads, with the CLI's
// configuration and token, and shows apps, logs, server meters and the changes AI agents have asked for.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"berthy/internal/agentclient"
	"berthy/internal/manifest"
	"berthy/internal/scope"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"
)

const usage = "usage: ui [-e ENV] [--project NAME] [--config CONFIG]"

// ValueFlags lists the options understood by Run. Each consumes the following argument.
func ValueFlags() []string { return []string{"-e", "--config", "--project"} }

// Run is "berthy ui [-e ENV] [--project NAME] [--config CONFIG]": it opens the interface on the terminal and returns when the
// person quits. It reads the configuration before checking for a terminal. No line it prints holds the token.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runWithUI(ctx, args, stdin, stdout, stderr, isTerminal, chooseFilteredContext, runDashboard)
}

func runWithUI(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, terminal func(any) bool, choose func(context.Context, string, []targetChoice, string, string, io.Reader, io.Writer) (scope.ID, bool, error), dashboard func(context.Context, *agentclient.Target, io.Reader, io.Writer, io.Writer) int) int {
	var env, config, project string
	var projectGiven, envGiven bool
	flags := ValueFlags()
	for i := 0; i < len(args); i++ {
		if slices.Contains(flags, args[i]) {
			if i+1 == len(args) {
				fmt.Fprintf(stderr, "missing value for %s\n%s\n", args[i], usage)
				return 2
			}
			i++
			switch args[i-1] {
			case "-e":
				env = args[i]
				envGiven = true
			case "--project":
				project = args[i]
				projectGiven = true
			default:
				config = args[i]
			}
		} else {
			fmt.Fprintf(stderr, "unknown argument %s\n%s\n", args[i], usage)
			return 2
		}
	}
	env, envFromVariable := agentclient.EnvironmentName(env, envGiven)
	if (envGiven || envFromVariable) && !scope.ValidEnvironment(env) {
		if envFromVariable {
			fmt.Fprintln(stderr, "BERTHY_ENV is not a valid environment")
			return 2
		}
		fmt.Fprintln(stderr, "valid -e environment required")
		return 2
	}
	if projectGiven && !scope.ValidProject(project) {
		fmt.Fprintln(stderr, "valid --project required")
		return 2
	}
	path, err := agentclient.ConfigPath(config)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if !envGiven {
		config, err := agentclient.ReadConfig(path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if len(config.SortedIDs()) == 0 {
			fmt.Fprintln(stderr, "no contexts configured")
			return 1
		}
		if envFromVariable && !projectGiven {
			name, ok, err := manifest.ProjectName(manifest.DefaultDir())
			if err != nil {
				fmt.Fprintln(stderr, "cannot read the project from the manifest")
				return 1
			}
			if ok {
				project = name
			}
		}
		choices := startupChoices(config, project, env)
		if len(choices) == 0 {
			fmt.Fprintln(stderr, "no contexts match the selected filters")
			return 1
		}
		id := choices[0].id
		if len(choices) > 1 {
			if !terminal(stdin) || !terminal(stdout) {
				fmt.Fprintln(stderr, "berthy ui needs a terminal")
				return 1
			}
			var selected bool
			id, selected, err = choose(ctx, path, choices, project, env, stdin, stdout)
			if errors.Is(err, context.Canceled) {
				return 130
			}
			if err != nil {
				fmt.Fprintln(stderr, "ui stopped:", err)
				return 1
			}
			if !selected {
				return 0
			}
		}
		project, env = id.Project, id.Environment
	}
	target, err := agentclient.ResolveContext(ctx, path, agentclient.Selector{Project: project, Environment: env, ManifestDir: manifest.DefaultDir()})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if !terminal(stdin) || !terminal(stdout) {
		fmt.Fprintln(stderr, "berthy ui needs a terminal")
		return 1
	}
	return dashboard(ctx, target, stdin, stdout, stderr)
}

func runDashboard(ctx context.Context, target *agentclient.Target, stdin io.Reader, stdout, stderr io.Writer) int {
	model := NewModel(newClient(ctx, target), target.Env, time.Now)
	program := tea.NewProgram(model, tea.WithContext(ctx), tea.WithoutSignalHandler(), tea.WithInput(stdin), tea.WithOutput(stdout))
	_, err := program.Run()
	model.shutdown()
	if model.interrupted {
		return 130
	}
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, tea.ErrProgramKilled) {
		fmt.Fprintln(stderr, "ui stopped:", target.Redact(err.Error()))
		return 1
	}
	return 0
}

// isTerminal reports whether a stream is a terminal.
func isTerminal(v any) bool {
	f, ok := v.(interface{ Fd() uintptr })
	return ok && term.IsTerminal(f.Fd())
}
