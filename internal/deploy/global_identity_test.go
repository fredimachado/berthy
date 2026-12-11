package deploy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"

	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

func TestGlobalVerificationKeepsReceiptIdentity(t *testing.T) {
	for _, change := range []string{"name reused", "spec changed"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				spec := json.RawMessage(`{"Name":"connector","Mode":{"Global":{}},"TaskTemplate":{"ContainerSpec":{"Image":"cloudflare/cloudflared@sha256:` + strings.Repeat("c", 64) + `","Labels":{"kedgr.operation":"op-new"}}}}`)
				f := &globalRolloutFake{eventedHealth: newEventedHealth(), spec: spec, status: &engine.ServiceStatus{DesiredTasks: 1}, tasks: []engine.ServiceTask{globalTask("retained-A", "n1", "op-new")}}
				docker := &loggedEngine{updatableFake: updatableFake{&boundFake{}}, calls: &callLog{}}
				e := &identityCluster{globalCompletionCluster: globalCompletionCluster{Engine: docker, f: f}, change: change}
				c := &Controller{Engine: e, Hosts: globalDeployHosts{host: docker}}
				receipt, err := json.Marshal(struct {
					ID   string          `json:"id"`
					Spec json.RawMessage `json:"spec"`
				}{"svc-global", spec})
				if err != nil {
					t.Fatal(err)
				}
				i := state.Intent{Kind: "update", Phase: "verified", Role: "connector", Name: "connector", ServiceID: "svc-global", Generation: "op-new", Receipt: receipt}
				app := manifest.App{Roles: map[string]manifest.Role{"connector": {Health: &manifest.Health{Test: []string{"CMD", "true"}}}}}
				err = c.verifyRollout(context.Background(), []state.Intent{i}, app)
				want := "service identity changed during rollout"
				if change == "spec changed" {
					want = "service changed after verification"
				}
				if !PublicMessage(want) {
					t.Errorf("changed-service refusal is not public: %q", want)
				}
				if err == nil || err.Error() != want {
					t.Errorf("verification accepted changed live service: %v, want %q", err, want)
				}
				if len(e.refs) < 2 || e.refs[0] != "connector" || e.refs[1] != "svc-global" {
					t.Errorf("status reads must use receipt ID after initial observation: %v", e.refs)
				}
			})
		})
	}
}

type identityCluster struct {
	globalCompletionCluster
	change string
	refs   []string
}

func (e *identityCluster) InspectService(ctx context.Context, ref string) (engine.ServiceSnapshot, error) {
	e.refs = append(e.refs, ref)
	live, err := e.globalCompletionCluster.InspectService(ctx, ref)
	if len(e.refs) == 1 || err != nil {
		return live, err
	}
	if e.change == "name reused" {
		if ref == "svc-global" {
			return engine.ServiceSnapshot{}, &engine.StatusError{Code: 404}
		}
		live.ID = "service-B"
	} else {
		live.Spec = json.RawMessage(strings.ReplaceAll(string(live.Spec), "op-new", "other-generation"))
	}
	return live, nil
}
