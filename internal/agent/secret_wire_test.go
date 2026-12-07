package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/deploy"
	"kedgr/internal/engine"
)

type failedSecretDocker struct{ *secretDocker }

func (d *failedSecretDocker) UpdateService(context.Context, string, uint64, json.RawMessage, *engine.RegistryAuth) error {
	return errors.New("update failed")
}

func TestSecretResultWire(t *testing.T) {
	fixture := func(t *testing.T, name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	check := func(t *testing.T, f *secretFixture, method, path, body, want string) {
		t.Helper()
		w := f.call(method, path, body)
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Fatalf("%s %s: %d %q want %q", method, path, w.Code, w.Body.String(), want)
		}
	}
	t.Run("inventory", func(t *testing.T) {
		f := newSecretFixture(t)
		check(t, f, "GET", "/secrets", "", "[]\n")
		check(t, f, "POST", "/secrets", fixture(t, "secret-set-named.json"), "{\"ok\":true}\n")
		check(t, f, "GET", "/secrets", "", "[{\"name\":\"API_KEY\",\"registry\":\"\"}]\n")
	})
	t.Run("plain preview", func(t *testing.T) {
		f := newSecretFixture(t)
		check(t, f, "POST", "/secrets", fixture(t, "secret-set-plain-preview.json"), "{\"action\":\"secret set\",\"exists\":false,\"name\":\"API_KEY\",\"registry\":\"\"}\n")
		check(t, f, "DELETE", "/secrets/API_KEY", fixture(t, "secret-delete.json"), "{\"action\":\"secret delete\",\"exists\":false,\"name\":\"API_KEY\"}\n")
		check(t, f, "POST", "/secrets", fixture(t, "secret-set-named.json"), "{\"ok\":true}\n")
		check(t, f, "DELETE", "/secrets/API_KEY", fixture(t, "secret-delete.json"), "{\"action\":\"secret delete\",\"exists\":true,\"name\":\"API_KEY\"}\n")
		check(t, f, "DELETE", "/secrets/API_KEY", `{"dry_run":false}`, "{\"ok\":true}\n")
	})
	t.Run("registry empty", func(t *testing.T) {
		f := newSecretFixture(t)
		check(t, f, "POST", "/secrets", fixture(t, "secret-set-registry-preview.json"), "{\"action\":\"secret set\",\"exists\":false,\"name\":\"GHCR_TOKEN\",\"registry\":\"ghcr.io\",\"services\":[]}\n")
		check(t, f, "POST", "/secrets", fixture(t, "secret-set-registry.json"), "{\"ok\":true,\"registry\":\"ghcr.io\",\"services\":[]}\n")
		check(t, f, "GET", "/secrets", "", "[{\"name\":\"GHCR_TOKEN\",\"registry\":\"ghcr.io\"}]\n")
	})
	t.Run("registry populated", func(t *testing.T) {
		f := newSecretFixture(t)
		check(t, f, "POST", "/secrets", fixture(t, "secret-set-registry.json"), "{\"ok\":true,\"registry\":\"ghcr.io\",\"services\":[]}\n")
		f.bindAPI()
		check(t, f, "POST", "/secrets", fixture(t, "secret-set-registry-preview.json"), "{\"action\":\"secret set\",\"exists\":true,\"name\":\"GHCR_TOKEN\",\"registry\":\"ghcr.io\",\"services\":[\"api-web\"]}\n")
		check(t, f, "POST", "/secrets", fixture(t, "secret-set-registry.json"), "{\"ok\":true,\"registry\":\"ghcr.io\",\"services\":[{\"name\":\"api-web\",\"updated\":true}]}\n")
	})
	t.Run("registry service failure", func(t *testing.T) {
		f := newSecretFixture(t)
		f.bindAPI()
		cfg := Config{Project: "demo", Environment: "lab", Tokens: []Token{{Name: "alice", Digest: Digest(apAdminToken), Scope: "admin"}}}
		engine1 := &failedSecretDocker{f.docker}
		f.h = NewDeploymentHandler(cfg, nil, nil, &deploy.Controller{Store: f.s, Engine: engine1, Hosts: hostOf(engine1), Environment: "lab"})
		check(t, f, "POST", "/secrets", fixture(t, "secret-set-registry.json"), "{\"ok\":true,\"registry\":\"ghcr.io\",\"services\":[{\"name\":\"api-web\",\"updated\":false,\"error\":\"service update failed\"}]}\n")
	})

	t.Run("registry unavailable", func(t *testing.T) {
		f := newSecretFixture(t)
		f.bindAPI()
		cfg := Config{Project: "demo", Environment: "lab", Tokens: []Token{{Name: "alice", Digest: Digest(apAdminToken), Scope: "admin"}}}
		f.h = NewDeploymentHandler(cfg, nil, nil, &deploy.Controller{Store: f.s, Environment: "lab"})
		check(t, f, "POST", "/secrets", fixture(t, "secret-set-registry-preview.json"), "{\"action\":\"secret set\",\"exists\":false,\"name\":\"GHCR_TOKEN\",\"registry\":\"ghcr.io\",\"services_error\":\"Docker unavailable\"}\n")
		check(t, f, "POST", "/secrets", fixture(t, "secret-set-registry.json"), "{\"ok\":true,\"registry\":\"ghcr.io\",\"services_error\":\"Docker unavailable\"}\n")
	})
}

func TestGuidedSecretProtectedPlanWire(t *testing.T) {
	f := newApprovalFixture(t, true, nil)
	body, err := os.ReadFile(filepath.Join("..", "api", "testdata", "secret-set-guide.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := f.hold("POST", "/secrets", apAgentAdmin, string(body))
	want := "{\"action\":\"secret set\",\"exists\":false,\"name\":\"API_KEY\",\"registry\":\"\"}"
	if string(h.Plan) != want {
		t.Fatalf("plan %s want %s", h.Plan, want)
	}
	if _, _, err := f.s.Secret(context.Background(), "API_KEY"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("planning changed secret: %v", err)
	}
}

func TestSecretSharedContracts(t *testing.T) {
	var _ func(*routeRuntime, routeCall, readRouteBody[api.SecretRequest]) = (*routeRuntime).handleSecretSet    //nolint:staticcheck // The explicit signature checks the wire contract.
	var _ func(*routeRuntime, routeCall, readRouteBody[api.SecretRequest]) = (*routeRuntime).handleSecretDelete //nolint:staticcheck // The explicit signature checks the wire contract.
	_ = api.SecretInfo{}
	_ = api.SecretPlan{}
	_ = api.SecretSetResult{}
	_ = api.RegistryRefresh{}
}
