package agent

import (
	"context"
	"encoding/json"
	"net/http"

	"berthy/internal/api"
	"berthy/internal/deploy"
)

// handleAuthorization answers POST authorization: what admission would decide now for the change the body describes, made
// by the calling token. It creates no operation, approval or audit row, records no token use, and reads neither the lock nor
// Docker.
func (rt *routeRuntime) handleAuthorization(call routeCall, read readRouteBody[api.AuthorizationQuery]) {
	q, err := read()
	if err != nil {
		writeError(call.w, 400, "bad_request", "invalid request")
		return
	}
	if q.Action != api.ActionDeploy {
		writeError(call.w, 400, "bad_request", "unsupported action")
		return
	}
	answer, err := rt.decideDeploy(call.r.Context(), call.actor, call.scope, q)
	if err != nil {
		writeError(call.w, 503, "state_unavailable", "state unavailable")
		return
	}
	_ = json.NewEncoder(call.w).Encode(answer) //nolint:errcheck // This final HTTP response has no remaining error-reporting channel.
}

// decideDeploy is what admission decides for POST deploys by actor, holding scope, with q's options. It calls the rules
// admission calls, in admission's order: the route's scope (dispatch); then, for an agent token, the protection read the gate
// makes before any handler runs; then the admin-only options (handleAdmission, which the gate's planning also runs, so a
// refused option is never held); then the hold.
func (rt *routeRuntime) decideDeploy(ctx context.Context, actor deploy.Actor, scope string, q api.AuthorizationQuery) (api.AuthorizationAnswer, error) {
	answer := api.AuthorizationAnswer{Caller: api.CallerInfo{Scope: scope, Agent: actor.Agent}}
	row := findEnvRoute([]string{"deploys"}, http.MethodPost, false)
	if !scopeAllows(scope, row.scope) {
		answer.Decision, answer.Reason = api.DecisionDenied, api.ReasonToken
		return answer, nil
	}
	// The gate reads protection before any handler for an agent token, and answers 503 when it cannot. holds reads nothing
	// for a person's token.
	held, err := rt.gate.holds(ctx, actor, bool(q.ManifestProtected))
	if err != nil {
		return api.AuthorizationAnswer{}, err
	}
	switch {
	case adminOptions(api.DeployRequest{Adopt: bool(q.Adopt), ReplaceExisting: bool(q.ReplaceExisting), AllowRecreate: bool(q.AllowRecreate)}) && !actor.Admin:
		answer.Decision, answer.Reason = api.DecisionDenied, api.ReasonAdminOption
	case held:
		answer.Decision, answer.Reason = api.DecisionRequiresApproval, api.ReasonProtected
	default:
		answer.Decision = api.DecisionAllowed
	}
	return answer, nil
}
