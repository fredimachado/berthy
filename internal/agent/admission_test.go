package agent

import (
	"context"
	"testing"

	"berthy/internal/api"
	"berthy/internal/manifest"
)

func TestScopeAllows(t *testing.T) {
	allowed := map[[2]string]bool{
		{"read", "read"}:     true,
		{"deploy", "read"}:   true,
		{"deploy", "deploy"}: true,
		{"admin", "read"}:    true,
		{"admin", "deploy"}:  true,
		{"admin", "admin"}:   true,
	}
	for _, have := range []string{"read", "deploy", "admin", "", "owner"} {
		for _, need := range []string{"read", "deploy", "admin", ""} {
			if got, want := scopeAllows(have, need), allowed[[2]string{have, need}]; got != want {
				t.Errorf("scopeAllows(%q, %q) = %t, want %t", have, need, got, want)
			}
		}
	}
}

func TestDeployAdmissionRefusesEachAdminOptionToANonAdmin(t *testing.T) {
	m, err := manifest.DecodeJSON([]byte(apManifestSource))
	if err != nil {
		t.Fatal(err)
	}
	for name, set := range map[string]func(*api.DeployRequest){
		"adopt":            func(r *api.DeployRequest) { r.Adopt = true },
		"revert_schema":    func(r *api.DeployRequest) { r.RevertSchema = true },
		"replace_existing": func(r *api.DeployRequest) { r.ReplaceExisting = true },
		"allow_recreate":   func(r *api.DeployRequest) { r.AllowRecreate = true },
	} {
		req := api.DeployRequest{App: "api", Version: apDigest, Manifest: *m, RequestID: "req-1"}
		set(&req)
		body := string(mustJSON(t, req))
		for _, tc := range []struct {
			fixture   string
			protected bool
			token     string
		}{
			{"unprotected", false, apDeployToken},
			{"protected", true, apAgentDeploy},
		} {
			t.Run(name+"/"+tc.fixture, func(t *testing.T) {
				f := newApprovalFixture(t, tc.protected, nil)
				w := f.call("POST", "/deploys", tc.token, body)
				if w.Code != 403 || w.Body.String() != `{"code":"forbidden","message":"forbidden"}`+"\n" {
					t.Fatalf("answer = %d %q, want 403 forbidden", w.Code, w.Body.String())
				}
				approvals, err := f.s.Approvals(context.Background(), "", f.now)
				if err != nil {
					t.Fatal(err)
				}
				if len(approvals) != 0 {
					t.Fatalf("a refused option was held: %+v", approvals)
				}
				f.noOperation()
			})
		}
	}
}
