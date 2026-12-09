package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/manifest"
)

func placedIngressManifest(t *testing.T, serversJSON, cloudflareExtra string) manifest.Manifest {
	t.Helper()
	image := "cloudflare/cloudflared@sha256:" + strings.Repeat("c", 64)
	servers := ""
	if serversJSON != "" {
		servers = `"servers":` + serversJSON + `,`
	}
	input := `{"project":"demo","network":"overlay",` + servers + `"ingress":{"cloudflare":{"account_id":"acct","api_token_secret":"CF_TOKEN","image":"` + image + `"` + cloudflareExtra + `}},` + apiApp(true) + `}`
	m, err := manifest.DecodeJSON([]byte(input))
	if err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	return *m
}

// An unplaced connector builds the exact same synthesized manifest as before placement existed, so an upgrade rolls
// nothing. A placed connector carries only its placement, the fields checkIngress needs, and for placement.server a
// minimal servers entry with no ssh or address.
func TestUnplacedConnectorManifestEqualsToday(t *testing.T) {
	unplaced := placedIngressManifest(t, `{"test":{"ssh":"ops@10.0.0.5","address":"10.0.0.5"}}`, `,"dns":false,"tunnel":"custom-tun"`)
	creq, err := connectorRequest(unplaced, Request{}, ingressEnv, true)
	if err != nil {
		t.Fatal(err)
	}
	app, _, err := unplaced.ConnectorApp()
	if err != nil {
		t.Fatal(err)
	}
	today := manifest.Manifest{
		Project:    unplaced.Project,
		Network:    unplaced.NetworkName(ingressEnv),
		Protected:  unplaced.Protected,
		Registries: unplaced.Registries,
		Apps:       map[string]manifest.App{manifest.ConnectorAppName: app},
		Connector:  true,
	}
	gotBytes, err := json.Marshal(creq.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	wantBytes, err := json.Marshal(today)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("unplaced synthesized manifest drifted:\ngot:  %s\nwant: %s", gotBytes, wantBytes)
	}
	if creq.Manifest.Ingress != nil || creq.Manifest.Servers != nil {
		t.Fatalf("unplaced synthesized manifest carried ingress=%v servers=%v", creq.Manifest.Ingress, creq.Manifest.Servers)
	}

	onServer := placedIngressManifest(t, `{"test":{"ssh":"ops@10.0.0.5","address":"10.0.0.5"},"other":{"ssh":"ops@10.0.0.6","address":"10.0.0.6"}}`, `,"dns":false,"tunnel":"custom-tun","replicas":2,"placement":{"server":"test"}`)
	sreq, err := connectorRequest(onServer, Request{}, ingressEnv, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := sreq.Manifest.Validate(); err != nil {
		t.Fatalf("synthesized placed manifest failed Validate: %v", err)
	}
	if got := sreq.Manifest.RoleWhere(manifest.ConnectorAppName, "connector"); !manifest.SameWhere(got, manifest.OnServer{Server: "test"}) {
		t.Fatalf("synthesized RoleWhere = %#v, want OnServer test", got)
	}
	raw, err := json.Marshal(sreq.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	servers, ok := doc["servers"].(map[string]any)
	if !ok || len(servers) != 1 {
		t.Fatalf("synthesized servers = %#v, want only test", doc["servers"])
	}
	srv, ok := servers["test"].(map[string]any)
	if !ok || len(srv) != 0 {
		t.Fatalf("synthesized servers.test = %#v, want empty object (no ssh, no address)", servers["test"])
	}
	ing, _ := doc["ingress"].(map[string]any)
	cf, _ := ing["cloudflare"].(map[string]any)
	for _, forbidden := range []string{"dns", "tunnel", "replicas"} {
		if _, present := cf[forbidden]; present {
			t.Fatalf("synthesized ingress.cloudflare carried %q: %s", forbidden, raw)
		}
	}

	onLabels := placedIngressManifest(t, `{"test":{"ssh":"ops@10.0.0.5","address":"10.0.0.5"}}`, `,"placement":{"labels":{"tier":"edge"}}`)
	lreq, err := connectorRequest(onLabels, Request{}, ingressEnv, true)
	if err != nil {
		t.Fatal(err)
	}
	if lreq.Manifest.Servers != nil {
		t.Fatalf("label-placed synthesized manifest carried servers: %#v", lreq.Manifest.Servers)
	}
}

// A placement change makes connectorCurrent false; dns, tunnel and server-address changes do not. Placement reaches
// the connector's Swarm service spec. An older release stored without an ingress block reads as Anywhere.
func TestConnectorCurrentTracksPlacementOnly(t *testing.T) {
	f := newIngressFixture(t)
	ctx := context.Background()
	seedDeployed(t, f.store, "api", apiBinding())

	base := placedIngressManifest(t, `{"test":{"ssh":"ops@10.0.0.5","address":"10.0.0.5"},"other":{"ssh":"ops@10.0.0.6","address":"10.0.0.6"}}`, `,"dns":true,"tunnel":"demo-test","placement":{"server":"test"}`)
	f.applyIngress("apply-placed", base)

	var spec struct {
		TaskTemplate struct {
			Placement struct {
				Constraints []string
			}
		}
	}
	if err := json.Unmarshal(f.connectorService().Spec, &spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.TaskTemplate.Placement.Constraints) != 1 || spec.TaskTemplate.Placement.Constraints[0] != "node.labels.kedgr.server==test" {
		t.Fatalf("connector constraints = %v, want [node.labels.kedgr.server==test]", spec.TaskTemplate.Placement.Constraints)
	}

	rel, err := f.store.Applied(ctx, manifest.ConnectorAppName)
	if err != nil {
		t.Fatal(err)
	}
	checkCurrent := func(name string, m manifest.Manifest, want bool) {
		t.Helper()
		creq, err := connectorRequest(m, Request{}, ingressEnv, true)
		if err != nil {
			t.Fatalf("%s: connectorRequest: %v", name, err)
		}
		if got := f.ctrl.connectorCurrent(ctx, creq, rel.Digest, false); got != want {
			t.Errorf("%s: connectorCurrent = %v, want %v", name, got, want)
		}
	}

	checkCurrent("unchanged", base, true)
	checkCurrent("dns change", placedIngressManifest(t, `{"test":{"ssh":"ops@10.0.0.5","address":"10.0.0.5"},"other":{"ssh":"ops@10.0.0.6","address":"10.0.0.6"}}`, `,"dns":false,"tunnel":"demo-test","placement":{"server":"test"}`), true)
	checkCurrent("tunnel change", placedIngressManifest(t, `{"test":{"ssh":"ops@10.0.0.5","address":"10.0.0.5"},"other":{"ssh":"ops@10.0.0.6","address":"10.0.0.6"}}`, `,"dns":true,"tunnel":"other-tunnel","placement":{"server":"test"}`), true)
	checkCurrent("server address and ssh change", placedIngressManifest(t, `{"test":{"ssh":"root@10.0.0.99","address":"10.0.0.99"},"other":{"ssh":"ops@10.0.0.6","address":"10.0.0.6"}}`, `,"dns":true,"tunnel":"demo-test","placement":{"server":"test"}`), true)
	checkCurrent("placement server change", placedIngressManifest(t, `{"test":{"ssh":"ops@10.0.0.5","address":"10.0.0.5"},"other":{"ssh":"ops@10.0.0.6","address":"10.0.0.6"}}`, `,"dns":true,"tunnel":"demo-test","placement":{"server":"other"}`), false)
	checkCurrent("placement to labels", placedIngressManifest(t, `{"test":{"ssh":"ops@10.0.0.5","address":"10.0.0.5"}}`, `,"dns":true,"tunnel":"demo-test","placement":{"labels":{"tier":"edge"}}`), false)
	checkCurrent("placement removed to anywhere", placedIngressManifest(t, `{"test":{"ssh":"ops@10.0.0.5","address":"10.0.0.5"}}`, `,"dns":true,"tunnel":"demo-test"`), false)

	// An older release stored without an ingress block decodes and resolves as Anywhere, and stays current for an unplaced manifest.
	f2 := newIngressFixture(t)
	seedDeployed(t, f2.store, "api", apiBinding())
	unplaced := ingressManifest(t, "")
	f2.applyIngress("apply-old", unplaced)
	oldRel, err := f2.store.Applied(ctx, manifest.ConnectorAppName)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := manifest.DecodeRelease(oldRel.Manifest, true)
	if err != nil {
		t.Fatalf("DecodeRelease(older): %v", err)
	}
	if decoded.Ingress != nil {
		t.Fatalf("older release unexpectedly has ingress: %#v", decoded.Ingress)
	}
	if got := decoded.RoleWhere(manifest.ConnectorAppName, "connector"); !manifest.SameWhere(got, manifest.Anywhere{}) {
		t.Fatalf("older release RoleWhere = %#v, want Anywhere", got)
	}
	creqSame, err := connectorRequest(unplaced, Request{}, ingressEnv, true)
	if err != nil {
		t.Fatal(err)
	}
	if !f2.ctrl.connectorCurrent(ctx, creqSame, oldRel.Digest, false) {
		t.Fatal("unplaced upgrade reported connector not current")
	}
	creqPlaced, err := connectorRequest(base, Request{}, ingressEnv, true)
	if err != nil {
		t.Fatal(err)
	}
	if f2.ctrl.connectorCurrent(ctx, creqPlaced, oldRel.Digest, false) {
		t.Fatal("adding placement to an unplaced connector reported current")
	}
}

// A connector placed with every_server emits a Global Swarm service with no Replicated mode, the sorted label
// constraints when labels are set, and start-first update order.
func TestConnectorEveryServerIsGlobal(t *testing.T) {
	image := "cloudflare/cloudflared@sha256:" + strings.Repeat("c", 64)
	for _, tc := range []struct {
		name            string
		extra           string
		wantConstraints []string
	}{
		{
			name:            "labelled",
			extra:           `,"placement":{"every_server":true,"labels":{"zone":"a","tier":"edge"}}`,
			wantConstraints: []string{"node.labels.tier==edge", "node.labels.zone==a"},
		},
		{
			name:            "all servers",
			extra:           `,"placement":{"every_server":true}`,
			wantConstraints: nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := placedIngressManifest(t, "", tc.extra)
			creq, err := connectorRequest(m, Request{}, ingressEnv, true)
			if err != nil {
				t.Fatal(err)
			}
			app := creq.Manifest.Apps[manifest.ConnectorAppName]
			role := app.Roles["connector"]
			order, _ := app.UpdateOrder("connector")
			where := creq.Manifest.RoleWhere(manifest.ConnectorAppName, "connector")
			raw, err := serviceSpec(ingressEnv, creq.Manifest.Project, manifest.ConnectorAppName, "connector",
				creq.Manifest.ServiceName(ingressEnv, manifest.ConnectorAppName, "connector"),
				"op-1", "net-1", image, func(v string) string { return creq.Manifest.VolumeName(ingressEnv, v) },
				nil, role, where, order, app.Deploy.DrainTimeout, nil, "json-file")
			if err != nil {
				t.Fatalf("serviceSpec: %v", err)
			}
			var spec struct {
				Mode struct {
					Global     *struct{}
					Replicated *struct{ Replicas int }
				}
				TaskTemplate struct {
					Placement *struct {
						Constraints []string
					}
				}
				UpdateConfig   struct{ Order string }
				RollbackConfig struct{ Order string }
			}
			if err := json.Unmarshal(raw, &spec); err != nil {
				t.Fatalf("unmarshal spec: %v", err)
			}
			if spec.Mode.Global == nil || spec.Mode.Replicated != nil || strings.Contains(string(raw), `"Replicated"`) {
				t.Fatalf("mode = %+v, raw = %s; want Global with no Replicated", spec.Mode, raw)
			}
			if spec.UpdateConfig.Order != manifest.StartFirst || spec.RollbackConfig.Order != manifest.StartFirst {
				t.Fatalf("orders = update:%q rollback:%q, want %q", spec.UpdateConfig.Order, spec.RollbackConfig.Order, manifest.StartFirst)
			}
			var gotConstraints []string
			if spec.TaskTemplate.Placement != nil {
				gotConstraints = spec.TaskTemplate.Placement.Constraints
			}
			if len(tc.wantConstraints) == 0 {
				if spec.TaskTemplate.Placement != nil {
					t.Fatalf("placement = %+v, want omitted", spec.TaskTemplate.Placement)
				}
				return
			}
			if len(gotConstraints) != len(tc.wantConstraints) {
				t.Fatalf("constraints = %v, want %v", gotConstraints, tc.wantConstraints)
			}
			for i, want := range tc.wantConstraints {
				if gotConstraints[i] != want {
					t.Fatalf("constraints[%d] = %q, want %q (all: %v)", i, gotConstraints[i], want, gotConstraints)
				}
			}
		})
	}
}

// desiredTasks returns Replicas for a replicated service, the count of eligible (ready, active) nodes matching every
// constraint for a global service, and "unsupported service mode" for anything else.
func TestDesiredTasksCountsEligibleMatchingNodes(t *testing.T) {
	ctx := context.Background()
	nodes := []engine.Node{
		{ID: "n1", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "edge1", "tier": "edge"}},
		{ID: "n2", State: "ready", Availability: "drain", Labels: map[string]string{"kedgr.server": "edge2", "tier": "edge"}},
		{ID: "n3", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "db1", "tier": "db"}},
	}

	globalLabelled := json.RawMessage(`{"Mode":{"Global":{}},"TaskTemplate":{"Placement":{"Constraints":["node.labels.tier==edge"]}}}`)
	got, err := desiredTasks(ctx, globalLabelled, nodes)
	if err != nil || got != 1 {
		t.Fatalf("global labelled desiredTasks = (%d, %v), want (1, nil)", got, err)
	}

	// A down node is not eligible even when active and labelled.
	withDown := append(append([]engine.Node(nil), nodes...), engine.Node{ID: "n4", State: "down", Availability: "active", Labels: map[string]string{"tier": "edge"}})
	if got, err := desiredTasks(ctx, globalLabelled, withDown); err != nil || got != 1 {
		t.Fatalf("global with down node = (%d, %v), want (1, nil)", got, err)
	}

	// Unconstrained global counts every eligible node.
	globalAll := json.RawMessage(`{"Mode":{"Global":{}}}`)
	if got, err := desiredTasks(ctx, globalAll, nodes); err != nil || got != 2 {
		t.Fatalf("global unconstrained = (%d, %v), want (2, nil)", got, err)
	}

	// Replicated returns Replicas (including 0) and rejects missing or negative counts.
	for _, tc := range []struct {
		name string
		spec string
		want int
	}{
		{"three replicas", `{"Mode":{"Replicated":{"Replicas":3}}}`, 3},
		{"zero replicas", `{"Mode":{"Replicated":{"Replicas":0}}}`, 0},
	} {
		if got, err := desiredTasks(ctx, json.RawMessage(tc.spec), nil); err != nil || got != tc.want {
			t.Errorf("%s: (%d, %v), want (%d, nil)", tc.name, got, err, tc.want)
		}
	}
	for _, bad := range []string{`{"Mode":{"Replicated":{}}}`, `{"Mode":{"Replicated":{"Replicas":-1}}}`} {
		if _, err := desiredTasks(ctx, json.RawMessage(bad), nil); err == nil {
			t.Errorf("accepted invalid replicated spec %s", bad)
		}
	}

	// Neither mode, or both modes, is "unsupported service mode".
	for _, bad := range []string{`{"Mode":{}}`, `{"Name":"x"}`, `{"Mode":{"Replicated":{"Replicas":1},"Global":{}}}`} {
		if _, err := desiredTasks(ctx, json.RawMessage(bad), nodes); err == nil || err.Error() != "unsupported service mode" {
			t.Errorf("spec %s: err = %v, want unsupported service mode", bad, err)
		}
	}
}
