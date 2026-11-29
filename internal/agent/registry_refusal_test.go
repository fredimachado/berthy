package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"berthy/internal/agentclient"
	"berthy/internal/api"
	"berthy/internal/deploy"
	"berthy/internal/manifest"
)

const registryRefusalHost = "ghcr.io"
const registryRefusalPassword = "fixture-private-registry-password"

func registryDeployRequest(t *testing.T, requestID string, dryRun bool) api.DeployRequest {
	t.Helper()
	m, err := manifest.DecodeJSON([]byte(registryManifest(registryRefusalHost)))
	if err != nil {
		t.Fatal(err)
	}
	return api.DeployRequest{Kind: "deploy", App: "api", Version: apDigest, Manifest: *m, RequestID: requestID, DryRun: dryRun}
}

func registryDeployBody(t *testing.T, req api.DeployRequest) string {
	t.Helper()
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRegistryCredentialRefusalThroughAgent(t *testing.T) {
	for _, tc := range []struct{ name, storedHost string }{
		{"absent", ""},
		{"wrong host", "other.example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newApprovalFixture(t, false, nil)
			if tc.storedHost != "" {
				putRegistryPassword(t, f.s, tc.storedHost, registryRefusalPassword)
			}
			req := registryDeployRequest(t, "registry-preview", true)
			w := f.call(http.MethodPost, "/deploys", apAdminToken, registryDeployBody(t, req))
			assertErrorResponse(t, w, http.StatusBadRequest, "operation_failed", "registry credential unavailable for image host")
			for _, private := range []string{apAdminToken, registryRefusalPassword} {
				if strings.Contains(w.Body.String(), private) {
					t.Error("registry refusal exposed a credential")
				}
			}
			if tc.storedHost == "" {
				if _, err := f.ctrl.Plan(t.Context(), deploy.Actor{ID: "admin", Admin: true}, deploy.Request{DeployRequest: req}); !errors.Is(err, sql.ErrNoRows) {
					t.Errorf("Plan error = %v, want sql.ErrNoRows in its chain", err)
				}
			}
		})
	}
}

func TestRegistryReadFailureStaysPrivate(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	putRegistryPassword(t, f.s, registryRefusalHost, registryRefusalPassword)
	db, err := sql.Open("sqlite", filepath.Join(f.dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// The registry is authenticated as part of the sealed record's identity.
	const otherHost = "corrupted-host.example"
	if _, err := db.ExecContext(t.Context(), `UPDATE secrets SET registry=? WHERE environment=? AND name=?`, otherHost, "lab", "REGISTRY_TOKEN"); err != nil {
		t.Fatal(err)
	}
	info, _, readErr := f.s.Secret(t.Context(), "REGISTRY_TOKEN")
	if readErr == nil || errors.Is(readErr, sql.ErrNoRows) || info.Registry != otherHost {
		t.Fatalf("expected a failed read after finding the row, got registry %q and error %v", info.Registry, readErr)
	}
	w := f.call(http.MethodPost, "/deploys", apAdminToken, registryDeployBody(t, registryDeployRequest(t, "registry-read-failure", true)))
	assertErrorResponse(t, w, http.StatusBadRequest, "operation_failed", "operation unavailable or invalid")
	for _, private := range []string{apAdminToken, registryRefusalPassword, otherHost, readErr.Error()} {
		if strings.Contains(w.Body.String(), private) {
			t.Error("registry refusal exposed private store details")
		}
	}
}

func TestAdmittedRegistryFailureKeepsPreflightCategory(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	drain := func() {
		t.Helper()
		if err := f.ctrl.Drain(context.Background()); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(drain)
	w := f.call(http.MethodPost, "/deploys", apAdminToken, registryDeployBody(t, registryDeployRequest(t, "registry-deploy", false)))
	var admitted struct {
		ID string `json:"operation_id"`
	}
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &admitted) != nil || admitted.ID == "" {
		t.Fatalf("admission = %d %s", w.Code, w.Body.String())
	}
	drain()
	const preflight = "deployment preflight failed"
	op, err := f.s.Operation(t.Context(), admitted.ID)
	if err != nil || op.State != "failed" || op.Err != preflight {
		t.Fatalf("stored operation = %q / %q, error %v", op.State, op.Err, err)
	}
	type publicOperationResult struct {
		ID    string `json:"id"`
		State string `json:"state"`
		Error string `json:"error"`
	}
	want := publicOperationResult{ID: admitted.ID, State: "failed", Error: preflight}
	path := "/operations/" + admitted.ID
	w = f.call(http.MethodGet, path, apReadToken, "")
	var got publicOperationResult
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got != want {
		t.Errorf("operation GET = %d %s, want %+v", w.Code, w.Body.String(), want)
	}
	w = f.call(http.MethodGet, path+"/events", apReadToken, "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("events = %d %v", w.Code, w.Header())
	}
	err = agentclient.ReadEvents(t.Context(), w.Body, func(event, data string) error {
		if event != "terminal" {
			return nil
		}
		var terminal struct {
			Status    string                `json:"status"`
			Operation publicOperationResult `json:"operation"`
		}
		if err := json.Unmarshal([]byte(data), &terminal); err != nil {
			return err
		}
		if terminal.Status != "failed" || terminal.Operation != want {
			t.Errorf("terminal = %s, want failed and %+v", data, want)
		}
		return agentclient.ErrStopEvents
	})
	if err != nil {
		t.Fatal(err)
	}
}
