package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"syscall"

	"kedgr/internal/scope"
	"kedgr/internal/state"
)

func runHasAppliedApps(args []string, out, errout io.Writer) (code int) {
	if len(args) != 3 || !scope.ValidProject(args[0]) || !scope.ValidEnvironment(args[1]) ||
		!path.IsAbs(args[2]) || path.Clean(args[2]) != args[2] || strings.ContainsRune(args[2], 0) {
		fmt.Fprintln(errout, "has-applied-apps: expected a project, an environment and an absolute clean state path")
		return 2
	}
	id := scope.ID{Project: args[0], Environment: args[1]}
	if err := id.CheckLength(); err != nil {
		fmt.Fprintln(errout, "has-applied-apps:", err)
		return 2
	}
	if code := asAgentUser("has-applied-apps", errout); code != 0 {
		return code
	}
	ctx, stop := commandContextFor(os.Interrupt, syscall.SIGTERM)
	defer finishInterrupt(ctx, stop, &code)
	return printAppliedApps(ctx, args[2], id, out, errout)
}

// printAppliedApps answers moving when the environment is being moved away or has moved (state.HandoffClosed), else
// applied or empty (plan-39 N39-9).
func printAppliedApps(ctx context.Context, stateDir string, id scope.ID, out, errout io.Writer) int {
	moving, err := state.HandoffClosed(ctx, stateDir, id)
	if err != nil {
		fmt.Fprintln(errout, "has-applied-apps: could not read applied apps")
		return 1
	}
	applied, err := state.HasAppliedApps(ctx, stateDir, id)
	if err != nil {
		fmt.Fprintln(errout, "has-applied-apps: could not read applied apps")
		return 1
	}
	answer := "empty\n"
	switch {
	case moving:
		answer = "moving\n"
	case applied:
		answer = "applied\n"
	}
	if _, err := io.WriteString(out, answer); err != nil {
		fmt.Fprintln(errout, "has-applied-apps: cannot write answer")
		return 1
	}
	return 0
}

func runAppliedPlacements(args []string, out, errout io.Writer) (code int) {
	if len(args) != 3 || !scope.ValidProject(args[0]) || !scope.ValidEnvironment(args[1]) ||
		!path.IsAbs(args[2]) || path.Clean(args[2]) != args[2] || strings.ContainsRune(args[2], 0) {
		fmt.Fprintln(errout, "applied-placements: expected a project, an environment and an absolute clean state path")
		return 2
	}
	id := scope.ID{Project: args[0], Environment: args[1]}
	if err := id.CheckLength(); err != nil {
		fmt.Fprintln(errout, "applied-placements:", err)
		return 2
	}
	if code := asAgentUser("applied-placements", errout); code != 0 {
		return code
	}
	ctx, stop := commandContextFor(os.Interrupt, syscall.SIGTERM)
	defer finishInterrupt(ctx, stop, &code)
	return printAppliedPlacements(ctx, args[2], id, out, errout)
}

func printAppliedPlacements(ctx context.Context, stateDir string, id scope.ID, out, errout io.Writer) int {
	reply, err := state.AppliedPlacements(ctx, stateDir, id)
	if err != nil {
		fmt.Fprintln(errout, "applied-placements: could not read applied placements")
		return 1
	}
	data, err := json.Marshal(reply)
	if err != nil {
		fmt.Fprintln(errout, "applied-placements: cannot write answer")
		return 1
	}
	if _, err := out.Write(append(data, '\n')); err != nil {
		fmt.Fprintln(errout, "applied-placements: cannot write answer")
		return 1
	}
	return 0
}
