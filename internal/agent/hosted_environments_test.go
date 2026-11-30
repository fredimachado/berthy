package agent

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"berthy/internal/scope"
)

func TestHostedEnvironmentsReturnsOnlySortedNames(t *testing.T) {
	ids := []scope.ID{{Project: "demo-two", Environment: "prod"}, {Project: "demo", Environment: "prod"}}
	sh, f := hostedFile(t, ids...)
	h := openClusterRouteHost(t, sh, f)
	for i, id := range ids {
		w := serve(h, "GET", id.APIPath()+"cluster/environments", adminOf(f, i), "")
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `["demo/prod","demo-two/prod"]` {
			t.Errorf("%s: %d %s", id, w.Code, w.Body.String())
		}
	}
}

func TestHostedEnvironmentsPreservesEnvironmentAuthorization(t *testing.T) {
	sh, f, ids, readers := clusterRouteFile(t)
	f.Environments[0].Protected = true
	agentToken := hostToken(ids[0], "b")
	f.Environments[0].Tokens = append(f.Environments[0].Tokens, Token{Name: "agent-reader", Scope: "read", Digest: Digest(agentToken), Agent: true})
	h := openClusterRouteHost(t, sh, f)
	for _, token := range []string{readers[0], agentToken} {
		w := serve(h, "GET", ids[0].APIPath()+"cluster/environments", token, "")
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `["demo/lab","shop/lab"]` {
			t.Errorf("listing: %d %s", w.Code, w.Body.String())
		}
		peer := serve(h, "GET", ids[1].APIPath()+"agent", token, "")
		if peer.Code != http.StatusUnauthorized {
			t.Errorf("peer agent: %d %s", peer.Code, peer.Body.String())
		}
	}
	for _, token := range []string{"bad-bearer", readers[1]} {
		w := serve(h, "GET", ids[0].APIPath()+"cluster/environments", token, "")
		if w.Code != http.StatusUnauthorized {
			t.Errorf("wrong bearer: %d %s", w.Code, w.Body.String())
		}
	}
	for _, id := range ids {
		rows, err := h.runtimes[id].deployment.Store.Approvals(context.Background(), "", time.Time{})
		if err != nil || len(rows) != 0 {
			t.Errorf("%s approvals: %v %v", id, rows, err)
		}
	}
}
