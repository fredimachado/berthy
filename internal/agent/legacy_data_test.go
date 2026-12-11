package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/deploy"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

// legacyData was a valid manifest in v2.1.0: two servers with no agent or address, and an image role that mounts a
// volume and a Compose app, neither of which names its server.
const legacyData = `{"project":"demo","network":"demo","servers":{"a":{"ssh":"ops@10.0.0.5"},"b":{"ssh":"ops@10.0.0.6"}},` +
	`"apps":{"api":{"kind":"image","image":"ghcr.io/acme/api","roles":{"web":{"volumes":["data:/data"]}}},` +
	`"db":{"kind":"compose","file":"db.yml"}}}`

// The cluster rules apply to a manifest submitted now. A release Kedgr stored before them still decodes, and the running
// manifest, which monitoring, scheduling and the app listings read, still assembles from it.
func TestALegacyReleaseWithDataStaysReadable(t *testing.T) {
	const appData = "an app with data must name its server in a cluster of several servers"
	_, err := manifest.DecodeJSON([]byte(legacyData))
	var ps manifest.Problems
	want := []string{
		"servers.a.address: required in a cluster of several servers",
		"servers.b.address: required in a cluster of several servers",
		"servers: exactly one server sets agent: true in a cluster of several servers",
		"apps.api.roles.web.placement: " + appData,
		"apps.db.placement: " + appData,
	}
	if !errors.As(err, &ps) || len(ps) != len(want) {
		t.Fatalf("submitted: %v, want %q", err, want)
	}
	for i, w := range want {
		if ps[i].Message != w {
			t.Fatalf("submitted[%d] = %q, want %q", i, ps[i].Message, w)
		}
	}
	if _, err := manifest.DecodeRelease([]byte(legacyData), false); err != nil {
		t.Fatalf("stored: %v", err)
	}
	s := openIngressStoreWithOpener(t, state.Open)
	recordRelease(t, s, "legacy", legacyData)
	m, err := runningManifest(context.Background(), s)
	if err != nil || len(m.Apps) != 2 || len(m.Servers) != 2 {
		t.Fatalf("running manifest: %d apps, %d servers, %v", len(m.Apps), len(m.Servers), err)
	}
}

// A v2.1.0-shaped manifest lists several servers with no agent: true and no address, plus a Compose app with data
// and no placement. Deploy admission refuses it with the cluster rules.
func TestDeployAdmissionRefusesV210MultiServerManifest(t *testing.T) {
	const composeFile = "services:\n  db:\n    image: postgres:16\n    networks: [env]\nvolumes:\n  data: {}\nnetworks:\n  env:\n    external: true\n    name: ${KEDGR_NETWORK}\n"
	req := api.DeployRequest{
		RequestID:   "req-v210",
		App:         "db",
		DryRun:      true,
		ComposeFile: composeFile,
		Manifest: manifest.Manifest{
			Project: "demo",
			Network: "overlay",
			Servers: map[string]manifest.Server{
				"a": {SSH: "ops@10.0.0.5"},
				"b": {SSH: "ops@10.0.0.6"},
			},
			Apps: map[string]manifest.App{
				"db": {Kind: "compose", File: "db.yml"},
			},
		},
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	f := newApprovalFixture(t, false, nil)
	if w := f.call("POST", "/deploys", apDeployToken, string(body)); w.Code != 400 {
		t.Fatalf("v2.1.0 multi-server deploy admission = %d %q, want 400", w.Code, w.Body.String())
	}
	f.noOperation()
	_, err = f.ctrl.Plan(context.Background(), deploy.Actor{ID: "deploy"}, deploy.Request{DeployRequest: req})
	var ps manifest.Problems
	want := []string{
		"servers.a.address: required in a cluster of several servers",
		"servers.b.address: required in a cluster of several servers",
		"servers: exactly one server sets agent: true in a cluster of several servers",
		"apps.db.placement: an app with data must name its server in a cluster of several servers",
	}
	if !errors.As(err, &ps) || len(ps) != len(want) {
		t.Fatalf("Plan err = %v, want %q", err, want)
	}
	for i, w := range want {
		if ps[i].Message != w {
			t.Errorf("Plan problem[%d] = %q, want %q", i, ps[i].Message, w)
		}
	}
}
