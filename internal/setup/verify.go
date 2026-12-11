package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"kedgr/internal/agentclient"
	"kedgr/internal/api"
	"kedgr/internal/scope"
)

// ErrUnreachable is what a DoctorFunc returns when the agent could not be reached at all, as opposed to answering with an
// error.
var ErrUnreachable = errors.New("unreachable")

// ErrServersUnauthorized indicates that GET servers was refused for authentication or authorization reasons.
var ErrServersUnauthorized = errors.New("unauthorized")

type serversAuthError struct {
	msg string
}

func (e *serversAuthError) Error() string { return e.msg }
func (e *serversAuthError) Unwrap() error { return ErrServersUnauthorized }

// DoctorFunc asks the agent at baseURL for the doctor of the hosted environment project/env with token.
type DoctorFunc func(ctx context.Context, baseURL, project, env, token string) ([]api.Check, error)

// ServersFunc asks the agent at baseURL for the cluster servers of the hosted environment project/env with token.
type ServersFunc func(ctx context.Context, baseURL, project, env, token string) ([]api.Server, error)

// httpDoctor is the DoctorFunc that sends the request from this machine, with a 5 second connect timeout.
func httpDoctor(ctx context.Context, baseURL, project, env, token string) ([]api.Check, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	prefix := scope.ID{Project: project, Environment: env}.APIPath()
	body, status, err := agentclient.Do(ctx, agentclient.NewHTTPClient(), u, prefix, token, "GET", "doctor", "", nil)
	if err != nil {
		if errors.Is(err, agentclient.ErrInvalidResponse) {
			return nil, err
		}
		return nil, ErrUnreachable
	}
	if status != 200 {
		msg := agentclient.Message(status, body)
		if status == 401 || status == 403 {
			return nil, &serversAuthError{msg: msg}
		}
		return nil, errors.New(msg)
	}
	return parseChecks(body)
}

func parseChecks(body []byte) ([]api.Check, error) {
	var d api.DoctorReport
	if json.Unmarshal(body, &d) != nil || len(d.Checks) == 0 {
		return nil, errors.New("the agent's doctor answer cannot be read")
	}
	return d.Checks, nil
}

// httpServers asks the agent for GET servers from this machine.
func httpServers(ctx context.Context, baseURL, project, env, token string) ([]api.Server, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	prefix := scope.ID{Project: project, Environment: env}.APIPath()
	body, status, err := agentclient.Do(ctx, agentclient.NewHTTPClient(), u, prefix, token, "GET", "servers", "", nil)
	if err != nil {
		if errors.Is(err, agentclient.ErrInvalidResponse) {
			return nil, err
		}
		return nil, ErrUnreachable
	}
	if status != 200 {
		msg := agentclient.Message(status, body)
		if status == 401 || status == 403 {
			return nil, &serversAuthError{msg: msg}
		}
		return nil, errors.New(msg)
	}
	return parseServers(body)
}

func parseServers(body []byte) ([]api.Server, error) {
	var rows []api.Server
	if json.Unmarshal(body, &rows) != nil {
		return nil, errors.New("the agent's servers answer cannot be read")
	}
	return rows, nil
}

// AdminToken is the live token this run made, or the token found for the CLI entry.
func (s *Session) AdminToken() string {
	token, _ := s.adminToken() //nolint:errcheck // A refused credential fails in adminToken callers; here absence is an empty string.
	return token
}

func (s *Session) adminToken() (string, error) {
	if s.Token != "" && s.TokenLive {
		return s.Token, nil
	}
	token, _, err := s.existingCredential()
	return token, err
}

func (s *Session) existingCredential() (string, agentclient.TokenSource, error) {
	if s.credentialRead {
		return s.credential, s.credentialSource, s.credentialErr
	}
	store := s.Opts.Tokens
	if !s.cliConfigKnown || !agentclient.StoreUsable(s.Opts.Project, s.Opts.Env, s.cliEntry) {
		store = nil
	}
	e := s.cliEntry
	if e.TokenEnv == "" {
		e.TokenEnv = s.TokenEnv
	}
	token, source, err := agentclient.FindToken(s.Opts.getenv, store, s.Opts.Project, s.Opts.Env, e)
	s.credentialRead = true
	var missing *agentclient.MissingTokenError
	if errors.As(err, &missing) {
		s.credential, s.credentialSource, s.credentialErr = "", "", nil
		return "", "", nil
	}
	if err != nil {
		s.credential, s.credentialSource, s.credentialErr = "", "", err
		return "", "", err
	}
	s.credential, s.credentialSource, s.credentialErr = token, source, nil
	return token, source, nil
}

// summarize turns the checks into the step's result: every critical check of the agent's own server must be ok.
// The cluster-wide servers check reports other servers' kedgr nodes, which may be down, behind or not yet registered
// while setting up or upgrading the agent's server first, so a non-ok servers check is reported as a note rather than
// failing verify.
func summarize(checks []api.Check) (string, error) {
	version := "unknown version"
	var failed, warned []string
	for _, c := range checks {
		if c.Name == "agent" && c.Detail != "" {
			version = c.Detail
		}
		if c.OK {
			continue
		}
		item := c.Name
		if c.Detail != "" {
			item += ": " + c.Detail
		}
		if c.Critical && c.Name != "servers" {
			failed = append(failed, item)
		} else {
			warned = append(warned, item)
		}
	}
	if len(failed) > 0 {
		return "", fmt.Errorf("doctor found %d critical %s: %s", len(failed), plural(len(failed), "problem", "problems"), strings.Join(failed, "; "))
	}
	ok := len(checks) - len(warned)
	detail := fmt.Sprintf("agent %s, %d of %d checks ok", version, ok, len(checks))
	if len(warned) > 0 {
		detail += " (not ok: " + strings.Join(warned, "; ") + ")"
	}
	return detail, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// verifyStep asks the new agent for its doctor. From this machine when it can reach the agent, from the server otherwise.
// Without a token it only checks that the agent answers.
func verifyStep(ctx context.Context, s *Session) (string, string, error) {
	if s.DryRun {
		// Without an admin token a real run only checks that the agent answers, with the health script. With one, it asks the
		// doctor from this machine, which sends no script; only a real run finds out whether this machine can reach the agent.
		if !s.dryHasToken() {
			s.Log.Would(healthScript(s.Opts.listen()))
		}
		return StatusSkipped, "would check the agent", nil
	}
	listen := s.Opts.listen()
	base := agentURL(listen)
	token, err := s.adminToken()
	if err != nil {
		return "", "", err
	}
	if token == "" {
		healthy, err := s.healthy(ctx)
		if err != nil {
			return "", "", err
		}
		if !healthy {
			return "", "", fmt.Errorf("the agent does not answer on %s", base)
		}
		return StatusOK, "the agent answers; run kedgr doctor with an admin token to check it fully", nil
	}
	doctor := s.Opts.Doctor
	if doctor == nil {
		doctor = httpDoctor
	}
	checks, err := doctor(ctx, base, s.Opts.Project, s.Opts.Env, token)
	prefix := ""
	switch {
	case err == nil:
	case errors.Is(err, ErrUnreachable):
		prefix = fmt.Sprintf("this machine cannot reach %s; checked on the server: ", base)
		if checks, err = s.doctorOnServer(ctx, listen, token); err != nil {
			var transport *SSHTransportError
			if errors.As(err, &transport) {
				safe := &SSHTransportError{Target: redactDoctor(transport.Target, token), reason: redactDoctor(transport.reason, token)}
				return "", "", fmt.Errorf("this machine cannot reach %s; checking on the server failed: %w", base, safe)
			}
			return "", "", fmt.Errorf("this machine cannot reach %s; checking on the server failed: %s", base, redactDoctor(err.Error(), token))
		}
	default:
		return "", "", errors.New(redactDoctor(err.Error(), token))
	}
	detail, err := summarize(checks)
	if err != nil {
		return "", "", errors.New(redactDoctor(err.Error(), token))
	}
	return StatusOK, redactDoctor(prefix+detail, token), nil
}

func redactDoctor(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "<token>")
}

// healthScript asks the server whether the agent answers on listen, for five seconds.
func healthScript(listen string) string { return waitScript(listen, 5) }

// dryHasToken says whether a real run would have an admin token to verify with.
func (s *Session) dryHasToken() bool {
	return s.dryToken || s.AdminToken() != ""
}

// healthy reports whether the agent answers /healthz, asked from the server.
func (s *Session) healthy(ctx context.Context) (bool, error) {
	res, err := s.R.Run(ctx, healthScript(s.Opts.listen()), nil)
	return res.Code == 0 && err == nil, err
}

// doctorOnServer passes the token separately on stdin after confirming a kedgr-setup-probe/2 binary.
func (s *Session) doctorOnServer(ctx context.Context, listen, token string) ([]api.Check, error) {
	if err := s.ensureFramedProbe(ctx, s.R, s.F); err != nil {
		return nil, err
	}
	id := scope.ID{Project: s.Opts.Project, Environment: s.Opts.Env}
	script := selectFramedProbeScript() + "exec " + probeAsAgent + "\"$probe_bin\" agent setup-probe doctor --listen " +
		shellQuote(listen) + " --scope " + shellQuote(id.String())
	res, err := s.R.Run(ctx, script, strings.NewReader(token+"\n"+ClusterSecretEnd))
	if err != nil {
		return nil, err
	}
	if res.Code != 0 {
		return nil, errors.New(failureText(Result{Stderr: []byte(redactDoctor(string(res.Stderr), token)), Code: res.Code}))
	}
	return parseChecks(res.Stdout)
}
