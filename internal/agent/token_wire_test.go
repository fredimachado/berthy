package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"berthy/internal/api"
	"berthy/internal/scope"
	"berthy/internal/state"
)

func TestTokenWire(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	fixture := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	check := func(method, path, body, want string) {
		t.Helper()
		w := f.call(method, path, apAdminToken, body)
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || w.Body.String() != want {
			t.Fatalf("%s %s: %d %v %q, want %q", method, path, w.Code, w.Header(), w.Body.String(), want)
		}
	}
	check("POST", "/tokens", fixture("token-create-preview.json"), "{\"action\":\"token create\",\"agent\":false,\"name\":\"compat\",\"scope\":\"read\"}\n")
	check("POST", "/tokens", fixture("token-create-expires.json"), "{\"action\":\"token create\",\"agent\":true,\"expires\":\"2030-01-01T00:00:00Z\",\"name\":\"compat\",\"scope\":\"deploy\"}\n")
	w := f.call("POST", "/tokens", apAdminToken, fixture("token-create.json"))
	var value struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	if !tokenPattern(scope.ID{Project: "demo", Environment: "lab"}).MatchString(value.Token) {
		t.Fatal("invalid token")
	}
	want := fmt.Sprintf("{\"agent\":false,\"name\":\"compat\",\"scope\":\"read\",\"token\":%q}\n", value.Token)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || w.Body.String() != want {
		t.Fatalf("create: %d %v %q, want %q", w.Code, w.Header(), w.Body.String(), want)
	}
	check("DELETE", "/tokens/compat", fixture("control-dry-run.json"), "{\"action\":\"token revoke\",\"agent\":false,\"name\":\"compat\",\"scope\":\"read\"}\n")
	check("DELETE", "/tokens/compat", fixture("control-execute.json"), "{\"name\":\"compat\",\"ok\":true}\n")
}

func TestControlWire(t *testing.T) {
	fixture := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	t.Run("key", func(t *testing.T) {
		f := newApprovalFixtureWithOpener(t, false, nil, state.Open)
		w := f.call("POST", "/key/rotate", apAdminToken, fixture("control-dry-run.json"))
		want := fmt.Sprintf("{\"old_key_id\":%q,\"values\":1,\"key_file\":%q,\"dry_run\":true}\n", f.s.KeyID(), filepath.Join(f.dir, "key"))
		if w.Code != 200 || w.Body.String() != want {
			t.Fatalf("key: %d %q want %q", w.Code, w.Body.String(), want)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		f := newApprovalFixtureWithOpener(t, false, nil, state.Open)
		f.observeTerminal()
		id, engine := runningRun(t, f)
		w := f.call("POST", "/operations/"+id+"/cancel", apAdminToken, fixture("control-dry-run.json"))
		want := fmt.Sprintf("{\"operation_id\":%q,\"kind\":\"run\",\"app\":\"api\",\"accepted\":true}\n", id)
		if w.Code != 200 || w.Body.String() != want {
			t.Fatalf("cancel: %d %q want %q", w.Code, w.Body.String(), want)
		}
		engine.once.Do(func() { close(engine.release) })
		f.waitTerminal(id)
	})
	t.Run("reject", func(t *testing.T) {
		f := newApprovalFixtureWithOpener(t, true, nil, state.Open)
		h := f.hold("POST", "/lock/acquire", apAgentDeploy, `{"message":"x"}`)
		w := f.call("POST", "/approvals/"+h.ID+"/reject", apAdminToken, fixture("control-reject.json"))
		want := fmt.Sprintf("{\"id\":%q,\"status\":\"rejected\"}\n", h.ID)
		if w.Code != 200 || w.Body.String() != want {
			t.Fatalf("reject: %d %q want %q", w.Code, w.Body.String(), want)
		}
	})
	t.Run("resolve", func(t *testing.T) {
		row := gateRows(t, false)["recovery resolve"]
		f := row.fixture(t)
		row.setup(f)
		op, err := f.s.Active(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		w := f.call("POST", "/operations/"+op.ID+"/resolve", apAdminToken, fixture("control-resolve.json"))
		want := fmt.Sprintf("{\"operation_id\":%q,\"kind\":\"deploy\",\"app\":\"api\",\"error\":\"service recovery required\",\"steps\":[],\"resolved\":false}\n", op.ID)
		if w.Code != 200 || w.Body.String() != want {
			t.Fatalf("resolve: %d %q want %q", w.Code, w.Body.String(), want)
		}
	})
}

func TestControlSharedContracts(t *testing.T) {
	var _ func(*routeRuntime, routeCall, readRouteBody[api.DryRunRequest]) = (*routeRuntime).handleCancel           //nolint:staticcheck // The explicit signature checks the wire contract.
	var _ func(*routeRuntime, routeCall, readRouteBody[api.ResolveRequest]) = (*routeRuntime).handleResolve         //nolint:staticcheck // The explicit signature checks the wire contract.
	var _ func(*routeRuntime, routeCall, readRouteBody[api.RejectRequest]) = (*routeRuntime).handleReject           //nolint:staticcheck // The explicit signature checks the wire contract.
	var _ func(*routeRuntime, routeCall, readRouteBody[api.TokenCreateRequest]) = (*routeRuntime).handleTokenCreate //nolint:staticcheck // The explicit signature checks the wire contract.
	_ = api.TokenInfo{}
	_ = api.TokenCreateResult{}
	_ = api.TokenRevokePlan{}
	_ = api.TokenRevoked{}
	_ = api.CancelPlan{}
	_ = api.RecoveryReport{Steps: []api.RecoveryStep{}}
}

func TestTokenListWire(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	f.makeToken(`{"name":"compat","scope":"read","expires":"2030-01-01T00:00:00Z"}`)
	w := f.call("GET", "/tokens", apAdminToken, "")
	want := `[{"name":"reader","scope":"read","agent":false,"origin":"config"},{"name":"ci","scope":"deploy","agent":false,"origin":"config"},{"name":"alice","scope":"admin","agent":false,"origin":"config","last_used":"2026-11-16T12:00:00Z"},{"name":"agent-read","scope":"read","agent":true,"origin":"config"},{"name":"claude","scope":"deploy","agent":true,"origin":"config"},{"name":"claude-admin","scope":"admin","agent":true,"origin":"config"},{"name":"claude-two","scope":"admin","agent":true,"origin":"config"},{"name":"compat","scope":"read","agent":false,"origin":"api","created":"2026-11-16T12:00:00Z","expires":"2030-01-01T00:00:00Z"}]` + "\n"
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || w.Body.String() != want {
		t.Fatalf("list: %d %v %q, want %q", w.Code, w.Header(), w.Body.String(), want)
	}
}
