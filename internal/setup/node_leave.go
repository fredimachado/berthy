package setup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"kedgr/internal/agent"
	"kedgr/internal/scope"
)

// LeaveSteps are the steps of kedgr setup -e ENV --server NAME --leave for a non-agent server.
func LeaveSteps() []Step {
	return []Step{
		{"connect", connectStep},
		{"cluster", leaveClusterStep},
		{"placement", leavePlacementStep},
		{"drain", leaveDrainStep},
		{"swarm", leaveSwarmStep},
		{"node", leaveNodeStep},
		{"unregister", leaveUnregisterStep},
		{"remove", leaveRemoveStep},
	}
}

func leaveClusterStep(ctx context.Context, s *Session) (string, string, error) {
	status, detail, err := nodeClusterStep(ctx, s)
	if err != nil {
		return "", "", err
	}
	f, err := s.facts(ctx)
	if err != nil {
		return "", "", err
	}
	if f.SwarmState == "active" {
		nodeID, err := readSwarmNodeID(ctx, s.R)
		if err != nil {
			return "", "", preserveTransport(err, "could not read this server's Swarm node ID")
		}
		inCluster, err := managerHasNode(ctx, s.agentR, nodeID)
		if err != nil {
			return "", "", err
		}
		if !inCluster {
			return "", "", errors.New("this server is in another Swarm")
		}
		s.joinedNodeID = nodeID
		s.leaveWorkerActive = true
		return status, detail, nil
	}
	s.leaveWorkerActive = false
	if id, err := findManagerNodeByServerLabel(ctx, s.agentR, s.Opts.Server); err != nil {
		return "", "", err
	} else if id != "" {
		s.joinedNodeID = id
	}
	return status, detail, nil
}

func findManagerNodeByServerLabel(ctx context.Context, r Runner, server string) (string, error) {
	script := "docker node ls --filter " + shellQuote("node.label=kedgr.server="+server) + " --format '{{.ID}}'"
	res, err := r.Run(ctx, script, nil)
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return "", errors.New("could not list the Swarm's nodes on the agent's server")
	}
	lines := nonEmptyLines(res.Stdout)
	if len(lines) == 1 {
		return strings.TrimSpace(lines[0]), nil
	}
	return "", nil
}

func leavePlacementStep(ctx context.Context, s *Session) (string, string, error) {
	envs := slices.Clone(s.agentCfg.Environments)
	slices.SortFunc(envs, func(a, b agent.Hosted) int {
		if c := cmp.Compare(a.Project, b.Project); c != 0 {
			return c
		}
		return cmp.Compare(a.Environment, b.Environment)
	})
	for _, env := range envs {
		id := scope.ID{Project: env.Project, Environment: env.Environment}
		apps, err := appliedApps(ctx, s.agentR, id, env.StateDir)
		if err != nil {
			return "", "", err
		}
		placements, err := readAppliedPlacements(ctx, s.agentR, id, env.StateDir)
		if err != nil {
			return "", "", err
		}
		if apps != appsEmpty && len(placements.Apps) == 0 {
			return "", "", fmt.Errorf("could not verify applied placements for %s", id)
		}
		for _, r := range placements.Retained {
			if r.Server == s.Opts.Server {
				return "", "", fmt.Errorf("app %s/%s/%s kept its data on %s; remove its volumes or deploy it there first", env.Project, env.Environment, r.App, s.Opts.Server)
			}
		}
		for _, app := range placements.Apps {
			if app.HasData && !app.Pinned {
				return "", "", fmt.Errorf("app %s/%s/%s has data and names no server; set placement.server before draining a server", env.Project, env.Environment, app.App)
			}
			if slices.Contains(app.Servers, s.Opts.Server) {
				return "", "", fmt.Errorf("app %s/%s/%s is placed on %s; move it first", env.Project, env.Environment, app.App, s.Opts.Server)
			}
		}
	}
	return StatusOK, fmt.Sprintf("no app is placed on %s", s.Opts.Server), nil
}

func leaveDrainStep(ctx context.Context, s *Session) (string, string, error) {
	if !s.leaveWorkerActive {
		return StatusOK, "already left the Swarm", nil
	}
	login := s.agentLogin.User
	if !ValidLogin(login) {
		return "", "", errors.New("could not determine the SSH login for draining this server")
	}
	baseCmd := shellQuote(binPath) + " agent server-op drain " + shellQuote(s.Opts.Server) + " " + shellQuote(login)
	realScript := "# server drain\nexec setpriv --reuid=kedgr --regid=kedgr --init-groups " + baseCmd + " </dev/null\n"
	if s.DryRun {
		s.Log.Would(realScript)
		dryScript := "# server drain\nexec setpriv --reuid=kedgr --regid=kedgr --init-groups " + baseCmd + " --dry-run </dev/null\n"
		res, err := s.agentR.Run(ctx, dryScript, nil)
		if err != nil {
			return "", "", err
		}
		if res.Code != 0 {
			return "", "", errors.New(failureText(res))
		}
		detail := strings.TrimSpace(string(res.Stdout))
		if detail == "" {
			detail = "would drain " + s.Opts.Server
		}
		return StatusWouldChange, detail, nil
	}
	res, err := s.agentR.Run(ctx, realScript, nil)
	if err != nil {
		return "", "", err
	}
	if res.Code != 0 {
		return "", "", errors.New(failureText(res))
	}
	detail := strings.TrimSpace(string(res.Stdout))
	if detail == "" {
		detail = "drained " + s.Opts.Server
	}
	return StatusChanged, detail, nil
}

func leaveSwarmStep(ctx context.Context, s *Session) (string, string, error) {
	if !s.leaveWorkerActive {
		return StatusOK, "not in a Swarm", nil
	}
	script := shellQuote(binPath) + " agent swarm-leave"
	if s.DryRun {
		s.Log.Would(script)
		return StatusWouldChange, "would leave the Swarm", nil
	}
	res, err := s.R.Run(ctx, script, nil)
	if err != nil || res.Code != 0 {
		return "", "", preserveTransport(err, "could not leave the Swarm")
	}
	return StatusChanged, "left the Swarm", nil
}

func leaveNodeStep(ctx context.Context, s *Session) (string, string, error) {
	box, err := probeNodeBox(ctx, s.R)
	if err != nil {
		return "", "", err
	}
	if !box.active && !box.enabled {
		return StatusOK, "kedgr-node is stopped and disabled", nil
	}
	script := "systemctl disable --now " + nodeUnitName + " 2>&1"
	if s.DryRun {
		s.Log.Would(script)
		return StatusWouldChange, "would disable and stop kedgr-node", nil
	}
	if _, err := s.change(ctx, "stopping "+nodeUnitName, script); err != nil {
		return "", "", err
	}
	return StatusChanged, "disabled and stopped kedgr-node", nil
}

func leaveUnregisterStep(ctx context.Context, s *Session) (string, string, error) {
	if s.joinedNodeID == "" {
		return StatusOK, "not registered", nil
	}
	regDigest, err := readServerDigest(ctx, s.agentR, s.joinedNodeID)
	if err != nil {
		return "", "", err
	}
	if regDigest == "" {
		return StatusOK, "not registered", nil
	}
	if s.DryRun {
		return StatusWouldChange, "would unregister " + s.Opts.Server, nil
	}
	if err := UnregisterServer(ctx, s.agentR, s.joinedNodeID); err != nil {
		return "", "", err
	}
	return StatusChanged, "unregistered " + s.Opts.Server, nil
}

func leaveRemoveStep(ctx context.Context, s *Session) (string, string, error) {
	if s.joinedNodeID == "" {
		return StatusOK, s.Opts.Server + " is already removed from the Swarm", nil
	}
	present, err := managerHasNode(ctx, s.agentR, s.joinedNodeID)
	if err != nil {
		return "", "", err
	}
	if !present {
		return StatusOK, s.Opts.Server + " is already removed from the Swarm", nil
	}
	login := s.agentLogin.User
	if !ValidLogin(login) {
		return "", "", errors.New("could not determine the SSH login for removing this server")
	}
	cmd := shellQuote(binPath) + " agent server-op remove " + shellQuote(s.Opts.Server) + " " + shellQuote(login)
	script := "# server remove\nexec setpriv --reuid=kedgr --regid=kedgr --init-groups " + cmd + " </dev/null\n"
	if s.DryRun {
		s.Log.Would(script)
		return StatusWouldChange, "would remove " + s.Opts.Server + " from the Swarm", nil
	}
	res, err := s.agentR.Run(ctx, script, nil)
	if err != nil {
		return "", "", err
	}
	if res.Code != 0 {
		return "", "", errors.New(failureText(res))
	}
	return StatusChanged, "removed " + s.Opts.Server + " from the Swarm", nil
}
