package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"kedgr/internal/scope"
	"kedgr/internal/setup"
	"kedgr/internal/state"
)

// The helpers setup runs on the server as the agent user, under setpriv, while it installs a moved environment (plan-39
// slice 6). Setup parses what they print and never shows it.
const (
	handoffStateCommand   = "handoff-state"   // PROJECT ENV STATE_DIR: the state's view of a move, as one JSON line
	handoffAdoptCommand   = "handoff-adopt"   // PROJECT ENV FILE ATTEMPT SHA256: state.AdoptCopy on an uploaded state
	handoffSwapCommand    = "handoff-swap"    // PROJECT ENV STATE_DIR ATTEMPT OLD_ATTEMPT: state.SwapCopy with the agent stopped
	handoffPublishCommand = "handoff-publish" // PROJECT ENV STATE_DIR: state.PublishCopy of state.db.part
	handoffKeyIDCommand   = "handoff-key-id"  // PROJECT ENV KEY_FILE: the public ID of the key in KEY_FILE, for decommission
)

// handoffPublishExists is handoff-publish's exit code when the environment already has a state.db; the moved-state script
// passes it on as setup's movedStateExists.
const handoffPublishExists = 4

// sha256Hex is the grammar of a SHA-256 in lowercase hex.
var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// serverPath reports whether p is an absolute, clean path on the server.
func serverPath(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p && !strings.ContainsRune(p, 0)
}

// helperScope reads the project and environment every helper starts with.
func helperScope(project, env string) (scope.ID, bool) {
	id := scope.ID{Project: project, Environment: env}
	return id, scope.ValidProject(project) && scope.ValidEnvironment(env) && id.CheckLength() == nil
}

// asAgentUser refuses a helper that does not run on the Linux server as the agent user, with exit 1.
func asAgentUser(name string, errout io.Writer) int {
	if runtime.GOOS != "linux" {
		fmt.Fprintln(errout, name, "runs on the server")
		return 1
	}
	u, err := user.Lookup("kedgr")
	if err != nil || u.Uid != strconv.Itoa(os.Geteuid()) {
		fmt.Fprintln(errout, name+": must run as the agent user")
		return 1
	}
	return 0
}

// handoffHelperUsage checks the arguments of the helper name, answering a usage error with exit 2.
func handoffHelperUsage(name string, args []string) (scope.ID, bool) {
	want := map[string]int{handoffStateCommand: 3, handoffAdoptCommand: 5, handoffSwapCommand: 5, handoffPublishCommand: 3, handoffKeyIDCommand: 3}[name]
	if len(args) != want || !serverPath(args[2]) {
		return scope.ID{}, false
	}
	id, ok := helperScope(args[0], args[1])
	switch name {
	case handoffAdoptCommand:
		ok = ok && setup.ValidMoveAttempt(args[3]) && sha256Hex.MatchString(args[4])
	case handoffSwapCommand:
		ok = ok && setup.ValidMoveAttempt(args[3]) && setup.ValidMoveAttempt(args[4]) && args[3] != args[4]
	}
	return id, ok
}

var handoffHelperUsageText = map[string]string{
	handoffStateCommand:   "expected a project, an environment and an absolute clean state path",
	handoffAdoptCommand:   "expected a project, an environment, an absolute clean file path, a move attempt and a SHA-256",
	handoffSwapCommand:    "expected a project, an environment, an absolute clean state path, a move attempt and the earlier attempt",
	handoffPublishCommand: "expected a project, an environment and an absolute clean state path",
	handoffKeyIDCommand:   "expected a project, an environment and an absolute clean key path",
}

func runHandoffHelper(name string, args []string, out, errout io.Writer) (code int) {
	id, ok := handoffHelperUsage(name, args)
	if !ok {
		fmt.Fprintln(errout, name+":", handoffHelperUsageText[name])
		return 2
	}
	if code := asAgentUser(name, errout); code != 0 {
		return code
	}
	ctx, stop := commandContextFor(os.Interrupt, syscall.SIGTERM)
	defer finishInterrupt(ctx, stop, &code)
	return handoffHelper(ctx, name, id, args, out, errout)
}

// handoffHelper runs the helper name on checked arguments, as the agent user.
func handoffHelper(ctx context.Context, name string, id scope.ID, args []string, out, errout io.Writer) int {
	switch name {
	case handoffStateCommand:
		return printHandoffState(ctx, args[2], id, out, errout)
	case handoffAdoptCommand:
		if err := state.AdoptCopy(ctx, args[2], id, args[3], args[4]); err != nil {
			fmt.Fprintln(errout, "handoff-adopt: the uploaded state was not adopted")
			return 1
		}
	case handoffSwapCommand:
		dir := args[2]
		if err := state.SwapCopy(ctx, dir, path.Join(dir, "state.db.next-"+args[3]), path.Join(dir, "state.db.discarded-"+args[4])); err != nil {
			fmt.Fprintln(errout, "handoff-swap: the state was not replaced")
			return 1
		}
	case handoffKeyIDCommand:
		return printHandoffKeyID(args[2], out, errout)
	case handoffPublishCommand:
		dir := args[2]
		if err := state.PublishCopy(dir, path.Join(dir, "state.db.part")); errors.Is(err, state.ErrStateExists) {
			fmt.Fprintln(errout, "handoff-publish: the environment already has a state.db")
			return handoffPublishExists
		} else if err != nil {
			fmt.Fprintln(errout, "handoff-publish: the state was not put in place")
			return 1
		}
	}
	return 0
}

func printHandoffState(ctx context.Context, stateDir string, id scope.ID, out, errout io.Writer) int {
	p, err := state.ProbeHandoff(ctx, stateDir, id)
	if err != nil {
		fmt.Fprintln(errout, "handoff-state: could not read the state")
		return 1
	}
	line, err := setup.EncodeHandoffState(p)
	if err != nil {
		fmt.Fprintln(errout, "handoff-state: could not read the state")
		return 1
	}
	if _, err := out.Write(line); err != nil {
		fmt.Fprintln(errout, "handoff-state: cannot write answer")
		return 1
	}
	return 0
}

// printHandoffKeyID prints the public ID of the key in keyFile, and nothing of the key itself (review S7-F3).
func printHandoffKeyID(keyFile string, out, errout io.Writer) int {
	id, err := state.KeyIDOfFile(keyFile)
	if err != nil {
		fmt.Fprintln(errout, "handoff-key-id: could not read the key")
		return 1
	}
	if _, err := fmt.Fprintln(out, id); err != nil {
		fmt.Fprintln(errout, "handoff-key-id: cannot write answer")
		return 1
	}
	return 0
}
