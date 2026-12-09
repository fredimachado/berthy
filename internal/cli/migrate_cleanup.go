package cli

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"kedgr/internal/agentclient"
	"kedgr/internal/api"
	"kedgr/internal/scope"
	"kedgr/internal/setup"
	"kedgr/internal/state"
)

// The fixed texts of kedgr migrate --cleanup (plan-39 slice 9, C39-15).
const (
	cleanupKeptVolume  = "kept: this volume was replaced after the move"
	cleanupKeptUnknown = "could not confirm which volumes the purge kept, so cleanup stopped before removing the environment's state: run kedgr migrate --cleanup again"
	// A kept volume's name is recorded, and a resumed cleanup has no token to redact it with (review S9-F6 r2).
	cleanupKeptNamesToken = "the old server's agent named a kept volume that contains this environment's token, so cleanup stopped before removing the environment's state: check the server's volumes by hand"
	cleanupNeedsToken     = "cleanup needs this environment's token from the local CLI configuration to ask the old server's agent: nothing was removed"
	// The local CLI configuration is needed only to infer the project; --project or the manifest's project needs none.
	cleanupNeedsProject = "cleanup needs the local CLI configuration to find this environment's project, and no location for it is known: give --project, or --config or KEDGR_CONFIG"
)

func cleanupNothing(id scope.ID) string {
	return "nothing to clean up: " + id.String() + " is not on this server"
}

func cleanupPartial(id scope.ID) error {
	return errors.New("the server holds a partial copy of " + id.String() + " that cleanup did not create: remove it by hand")
}

func cleanupNotMoved(id scope.ID) error {
	return errors.New(id.String() + " on this server has not moved: use kedgr setup --remove")
}

// cleanupRun is kedgr migrate --cleanup: it removes, from the old server a finished move left behind, the environment's
// copy. Records are read first, so a cleanup cut short resumes from its record (plan-39 slice 9).
type cleanupRun struct {
	id    scope.ID
	s     *setup.Session
	agent func(listen string) (handoffAgent, error) // the old server's agent at its agent.json address, with the local entry's token
	show  func(setup.StepResult)
	// What the run found and left to say.
	failed string
	lines  []string
}

// run returns whether the cleanup finished, or found nothing to clean up.
func (c *cleanupRun) run(ctx context.Context) bool {
	var recorded setup.CleanupRecord
	records := setup.Step{Name: "records", Run: func(ctx context.Context, s *setup.Session) (string, string, error) {
		var err error
		if recorded, err = setup.ReadCleanupRecord(ctx, s); err != nil {
			return "", "", err
		}
		switch recorded.(type) {
		case setup.OrdinaryRemovalRecord:
			// kedgr setup --remove started this removal, and only it finishes one (review S9-F1).
			return "", "", setup.OrdinaryRemovalPending(c.id)
		case setup.DecommissionRecord:
			return setup.StatusOK, "resuming the recorded decommission", nil
		case setup.MovedRemovalRecord:
			return setup.StatusOK, "resuming the recorded removal", nil
		}
		return setup.StatusOK, "no cleanup is pending", nil
	}}
	if !c.steps(ctx, c.s, []setup.Step{setup.ConnectStep(), records}) {
		return false
	}
	switch r := recorded.(type) {
	case setup.DecommissionRecord:
		return c.resume(ctx, r.Moved, setup.DecommissionSteps(r.Moved))
	case setup.MovedRemovalRecord:
		return c.resume(ctx, r.Moved, setup.MovedRemovalSteps(r.Moved))
	}
	var found setup.CleanupCopy
	nothing := false
	probe := setup.Step{Name: "probe", Run: func(ctx context.Context, s *setup.Session) (string, string, error) {
		var err error
		if found, err = setup.ProbeCleanup(ctx, s); err != nil {
			return "", "", err
		}
		switch {
		case !found.Hosted && !found.HasState:
			nothing = true
			return setup.StatusOK, cleanupNothing(c.id), nil
		case found.Hosted != found.HasState:
			return "", "", cleanupPartial(c.id)
		}
		return setup.StatusOK, "the server holds " + c.id.String(), nil
	}}
	if !c.steps(ctx, c.s, []setup.Step{probe}) {
		return false
	}
	if nothing {
		c.lines = append(c.lines, cleanupNothing(c.id))
		return true
	}
	purge := false
	// What the removal or decommission records, so that a cut cleanup resumes as one (review S9-F1, S9-F2).
	moved := &setup.MovedCopy{Attempt: found.Probe.Handoff.Attempt}
	check := setup.Step{Name: "check", Run: func(ctx context.Context, s *setup.Session) (string, string, error) {
		var err error
		if purge, err = cleanupDecision(c.id, found.Probe); err != nil {
			return "", "", err
		}
		if err := setup.CheckCleanupEntry(s.Opts, found.Listen); err != nil {
			return "", "", err
		}
		if moved.Listen, err = setup.NormalListen(found.Listen); err != nil {
			return "", "", err
		}
		if purge {
			if err := c.completed(ctx, found); err != nil {
				return "", "", err
			}
			return setup.StatusOK, "the move finished and its volumes are still here", nil
		}
		// Resolve the token and validate the kept-volume inventory before naming or removing containers.
		if moved.Kept, err = c.keptVolumes(ctx, found); err != nil {
			return "", "", err
		}
		return setup.StatusOK, "the move finished and its volumes are gone", nil
	}}
	steps := []setup.Step{check, setup.OneOffContainersStep(), {Name: "purge", Run: func(ctx context.Context, s *setup.Session) (string, string, error) {
		status, detail := setup.StatusSkipped, "the move's volumes were already removed"
		if purge {
			if s.DryRun {
				return setup.StatusWouldChange, "would remove the volumes the move copied", nil
			}
			a, err := c.agent(found.Listen)
			if err != nil {
				return "", "", err
			}
			if err := a.purge(ctx, found.Probe.Handoff.Attempt); err != nil {
				return "", "", err
			}
			// Record the volumes the purge kept before removing the state that names them.
			if moved.Kept, err = c.keptVolumes(ctx, found); err != nil {
				return "", "", err
			}
			status, detail = setup.StatusChanged, "removed the volumes the move copied"
		}
		return status, detail, nil
	}}}
	if !c.steps(ctx, c.s, steps) {
		return false
	}
	if purge && c.s.DryRun {
		// The removal refuses a copy the purge has not cleared, so a dry run cannot run its steps yet; it says which path
		// the live run takes (review S9-F5).
		preview := setup.StepResult{Step: "remove", Status: setup.StatusWouldChange, Detail: "would remove " + c.id.String() + " from this server after the purge"}
		if found.OnlyHosted {
			preview.Step, preview.Detail = "decommission", "would retire this server's agent after the purge: stop and disable kedgr.service, move agent.json aside, and remove "+c.id.String()
		}
		c.show(preview)
		return true
	}
	if found.OnlyHosted {
		return c.remove(ctx, moved.Kept, setup.DecommissionSteps(*moved))
	}
	return c.remove(ctx, moved.Kept, setup.MovedRemovalSteps(*moved))
}

// resume finishes the removal or decommission a cleanup recorded. The local entry is checked again on every resume,
// against the address the record holds and, while agent.json exists, against its address, which must still be the
// recorded one (review S9-F2).
func (c *cleanupRun) resume(ctx context.Context, moved setup.MovedCopy, steps []setup.Step) bool {
	entry := setup.Step{Name: "entry", Run: func(ctx context.Context, s *setup.Session) (string, string, error) {
		if err := setup.CheckResumedCleanup(ctx, s, moved); err != nil {
			return "", "", err
		}
		return setup.StatusOK, "the local CLI configuration does not point at this server", nil
	}}
	if !c.steps(ctx, c.s, []setup.Step{entry}) {
		return false
	}
	return c.remove(ctx, moved.Kept, steps)
}

// cleanupDecision says, from what the state says of the move, whether the volumes are to be purged first; it refuses a
// copy whose move is not finished, or that never moved. A moved copy is purged only once its agent shows the new server's
// completion (completed).
func cleanupDecision(id scope.ID, p state.HandoffProbe) (bool, error) {
	h := p.Handoff
	switch {
	case !p.HasRow || h.Side != state.HandoffSource:
		return false, cleanupNotMoved(id)
	case h.Phase == state.HandoffCleared:
		return false, nil
	case h.Phase == state.HandoffMoved:
		return true, nil
	case h.Phase == state.HandoffStopping || h.Phase == state.HandoffParked:
		return false, setup.ErrMoveNotFinished
	}
	return false, cleanupNotMoved(id)
}

// completed refuses a moved copy whose agent does not hold the new server's completion of the move the state names. The
// state helper's line carries no completion, so the agent is asked (GET handoff), which changes nothing.
func (c *cleanupRun) completed(ctx context.Context, found setup.CleanupCopy) error {
	a, err := c.agent(found.Listen)
	if err != nil {
		return err
	}
	st, err := a.status(ctx, false)
	if err != nil {
		return err
	}
	if st.Side != "source" || st.Phase != "moved" || st.Attempt != found.Probe.Handoff.Attempt || !st.Completed {
		return setup.ErrMoveNotFinished
	}
	return nil
}

// keptVolumes reads from the old server's agent the volumes the cleared move kept. Anything but the cleared move of the
// attempt the state names, with its list of volumes, is refused before cleanup removes anything: only a complete answer
// establishes that no volume was kept.
func (c *cleanupRun) keptVolumes(ctx context.Context, found setup.CleanupCopy) ([]string, error) {
	a, err := c.agent(found.Listen)
	if err != nil {
		return nil, err
	}
	// The status decodes into a fresh value, so a list left out or sent as null leaves Volumes nil, and [] makes it empty.
	st, err := a.status(ctx, false)
	if err != nil || st.Volumes == nil || st.Side != "source" || st.Phase != "cleared" || st.Attempt != found.Probe.Handoff.Attempt {
		return nil, errors.New(cleanupKeptUnknown)
	}
	kept := []string{}
	for _, v := range st.Volumes {
		// A cleared source lists each volume the move recorded with its outcome, and each volume it left with its reason
		// and none. Any other entry leaves unknown whether that volume was kept (review FX-F1).
		recorded := v.Movable && v.Reason == "" && (v.Status == state.VolumePurged || v.Status == state.VolumeForeign)
		left := !v.Movable && v.Reason != "" && v.Status == ""
		if !recorded && !left {
			return nil, errors.New(cleanupKeptUnknown)
		}
		if v.Status != state.VolumeForeign {
			continue
		}
		if !setup.ValidKeptVolume(v.Name) {
			return nil, errors.New(cleanupKeptUnknown)
		}
		// The name is recorded, and a cleanup resumed from the record has no token to redact it with (review S9-F6 r2).
		if a.t.Token != "" && strings.Contains(v.Name, a.t.Token) {
			return nil, errors.New(cleanupKeptNamesToken)
		}
		kept = append(kept, v.Name)
	}
	return kept, nil
}

// remove names the volumes the purge kept, then runs the removal steps after the cleanup's own connect, on a session of
// their own that keeps the login.
func (c *cleanupRun) remove(ctx context.Context, kept []string, steps []setup.Step) bool {
	if len(steps) > 0 && steps[0].Name == "connect" {
		steps = steps[1:]
	}
	for _, name := range kept {
		c.lines = append(c.lines, "volume "+name+" "+cleanupKeptVolume)
	}
	s := &setup.Session{R: c.s.R, Opts: c.s.Opts, DryRun: c.s.DryRun, Log: c.s.Log, Login: c.s.Login}
	return c.steps(ctx, s, steps)
}

// steps runs steps on s and records the one that failed.
func (c *cleanupRun) steps(ctx context.Context, s *setup.Session, steps []setup.Step) bool {
	return setup.Run(ctx, s, steps, func(r setup.StepResult) {
		if r.Status == setup.StatusFailed {
			c.failed = r.Step
		}
		c.show(r)
	})
}

// cleanupAgent is the old server's agent at listen, its agent.json address, under the environment's prefix, with token.
func cleanupAgent(id scope.ID, token, listen string) handoffAgent {
	t := &agentclient.Target{Project: id.Project, Env: id.Environment, Base: &url.URL{Scheme: "http", Host: listen}, Prefix: id.APIPath(),
		Token: token}
	return handoffAgent{c: agentclient.NewHTTPClient(), t: t}
}

func (a handoffAgent) purge(ctx context.Context, attempt string) error {
	return a.call(ctx, http.MethodPost, "handoff/purge", "", api.HandoffAttempt{Attempt: attempt}, nil)
}

// runCleanup is kedgr migrate --cleanup. The environment is resolved without credentials, and the local entry's token only
// when the run asks the old server's agent (review S9-F3): the move carried the tokens, so it is valid there too. The
// configuration's location is resolved only then, or to infer the project: a server cleanup can finish over SSH alone
// needs none, and a missing location counts as no entry (review S9-F3 r2).
func runCleanup(ctx context.Context, cmd migrateCommand, sel agentclient.Selector, out, errout io.Writer) int {
	f := cmd.f
	id, err := cleanupIdentity(cmd, sel)
	if err != nil {
		printRefusal(errout, terminalSafe(err.Error()), !f.asJSON)
		return 1
	}
	printBanner(errout, id, "on "+cmd.host, cmd.envFromVariable, !f.asJSON)
	report := migrateReport{Project: id.Project, Environment: id.Environment, DryRun: f.dry, Cleanup: true, Steps: []setup.StepResult{}}
	progress := newProgressLine(errout, !f.asJSON && !f.verbose && stderrTerminal(errout))
	words := !f.verbose && stderrTerminal(out)
	token := ""
	// Every step's detail is redacted with the token once it is resolved, as a move's are (review S8-F6).
	show := func(r setup.StepResult) {
		r.Detail = redactSecretText(r.Detail, token)
		report.Steps = append(report.Steps, r)
		if !f.asJSON {
			progress.Finish(out, r, words)
		}
	}
	sel.Project = id.Project
	resolve := func() (string, error) {
		if token == "" {
			path, err := agentclient.ConfigPath(f.config)
			if err != nil {
				return "", errors.New(cleanupNeedsToken)
			}
			src, err := migrateSource(ctx, path, sel)
			if err != nil || src.target.Token == "" {
				return "", errors.New(cleanupNeedsToken)
			}
			token = src.target.Token
		}
		return token, nil
	}
	c, err := newCleanupRun(cmd, id, resolve, show, progress.Start, errout)
	if err != nil {
		progress.Close()
		printRefusal(errout, terminalSafe(err.Error()), !f.asJSON)
		return 1
	}
	report.OK = c.run(ctx)
	progress.Close()
	report.StoppedAt = c.failed
	for _, line := range c.lines {
		report.Messages = append(report.Messages, terminalSafe(line))
	}
	return finishMigrateReport(out, errout, report, f.asJSON, cmd.selector, token)
}

// cleanupIdentity is the environment cleanup works on: -e with --project or the manifest's project, which need no local
// entry, or else the one project whose local entry has that environment.
func cleanupIdentity(cmd migrateCommand, sel agentclient.Selector) (scope.ID, error) {
	project := cmd.f.project
	if project == "" && cmd.manifest != nil {
		project = cmd.manifest.Project
	}
	if project == "" {
		path, err := agentclient.ConfigPath(cmd.f.config)
		if err != nil {
			return scope.ID{}, errors.New(cleanupNeedsProject)
		}
		details, err := agentclient.InspectTarget(agentclient.ChoiceValue{Value: path}, sel, "")
		if err != nil {
			return scope.ID{}, err
		}
		project = details.Project.Value
	}
	id := scope.ID{Project: project, Environment: cmd.f.env}
	if !scope.ValidProject(id.Project) || !scope.ValidEnvironment(id.Environment) {
		return scope.ID{}, errors.New("cleanup requires a valid project and environment")
	}
	return id, id.CheckLength()
}

// newCleanupRun reaches the old server the command selected. token resolves the local entry's token when the run first
// asks the old server's agent.
func newCleanupRun(cmd migrateCommand, id scope.ID, token func() (string, error), show func(setup.StepResult), started func(string),
	errout io.Writer) (*cleanupRun, error) {
	runner, err := newSetupRunner(cmd.host, false)
	if err != nil {
		return nil, err
	}
	opts := setup.Options{Env: id.Environment, Project: id.Project, CLIConfig: cmd.f.config, StepStarted: started}
	s := &setup.Session{R: runner, Opts: opts, DryRun: cmd.f.dry}
	if cmd.f.verbose {
		s.Log = setupCommandLog(errout, cmd.f.asJSON)
		s.R = setup.Recording(runner, s.Log)
	}
	agent := func(listen string) (handoffAgent, error) {
		t, err := token()
		if err != nil {
			return handoffAgent{}, err
		}
		return cleanupAgent(id, t, listen), nil
	}
	return &cleanupRun{id: id, s: s, show: show, agent: agent}, nil
}
