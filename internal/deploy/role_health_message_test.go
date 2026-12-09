package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/manifest"
)

func TestDeployOfRoleWithoutHealthNamesTheRole(t *testing.T) {
	one := 1
	m := dockerManifest(nil)
	app := m.Apps["web"]
	app.Roles = map[string]manifest.Role{"worker": {Replicas: &one}}
	m.Apps["web"] = app
	e := &positiveEngine{}
	s := openStore(t)
	engine1 := dockerSpecs{e}
	c := Controller{rolloutHold: zeroTestRolloutHold(), Engine: engine1, Hosts: hostOf(engine1), Store: s, Environment: "test"}
	op, _, err := admit(t, &c, context.Background(), Actor{ID: "admin"}, Request{DeployRequest: api.DeployRequest{RequestID: "no-health", App: "web", Version: "sha256:" + strings.Repeat("a", 64), Manifest: m}})
	if err != nil {
		t.Fatal(err)
	}
	got := waitOperation(t, &c, op.ID)
	want := "role web/worker has no health check; set health on the role or add a HEALTHCHECK to its image"
	if got.State != "failed" || got.Err != want {
		t.Fatalf("state %s err %q, want failed %q", got.State, got.Err, want)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.spec != nil {
		t.Fatalf("created service: %s", e.spec)
	}
}

func TestServiceSpecRefusesOnlyAMissingHealthcheckAsRoleHealthcheck(t *testing.T) {
	one := 1
	volumeName := func(s string) string { return s }
	for _, tc := range []struct {
		name         string
		role         manifest.Role
		imageHealth  json.RawMessage
		drain        string
		wantSentinel bool
	}{
		{name: "nil image health", role: manifest.Role{Replicas: &one}, wantSentinel: true},
		{name: "empty image health", role: manifest.Role{Replicas: &one}, imageHealth: json.RawMessage(`{}`), wantSentinel: true},
		{name: "NONE image health", role: manifest.Role{Replicas: &one}, imageHealth: json.RawMessage(`{"Test":["NONE"]}`), wantSentinel: true},
		{name: "invalid drain", role: manifest.Role{Replicas: &one, Health: &manifest.Health{Test: []string{"CMD", "true"}}}, drain: "bogus"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drain := tc.drain
			if drain == "" {
				drain = "1s"
			}
			_, err := serviceSpec("test", "proj", "web", "worker", "service", "operation", "net", "image", volumeName, nil, tc.role, manifest.Anywhere{}, "start-first", drain, tc.imageHealth, "")
			if err == nil {
				t.Fatal("expected error")
			}
			if got := errors.Is(err, errRoleHealthcheck); got != tc.wantSentinel {
				t.Fatalf("errors.Is(err, errRoleHealthcheck)=%v want %v (err=%v)", got, tc.wantSentinel, err)
			}
		})
	}
}
