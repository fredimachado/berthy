package deploy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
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

type globalRolloutFake struct {
	*eventedHealth
	mu    sync.Mutex
	spec  json.RawMessage
	nodes []engine.Node
	tasks []engine.ServiceTask
}

func (f *globalRolloutFake) InspectService(_ context.Context, name string) (engine.ServiceSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.spec == nil {
		return engine.ServiceSnapshot{}, &engine.StatusError{Code: 404}
	}
	return engine.ServiceSnapshot{ID: "svc-global", Version: 1, Spec: append(json.RawMessage(nil), f.spec...)}, nil
}

func (f *globalRolloutFake) CreateService(_ context.Context, spec json.RawMessage, _ *engine.RegistryAuth) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spec = append(json.RawMessage(nil), spec...)
	return "svc-global", nil
}

func (f *globalRolloutFake) UpdateService(_ context.Context, _ string, _ uint64, spec json.RawMessage, _ *engine.RegistryAuth) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spec = append(json.RawMessage(nil), spec...)
	return nil
}

func (f *globalRolloutFake) DeleteService(context.Context, string) error { return nil }

func (f *globalRolloutFake) ServiceTasks(context.Context, string) ([]engine.ServiceTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls.Add(1)
	return append([]engine.ServiceTask(nil), f.tasks...), nil
}

func (f *globalRolloutFake) TaskHealth(context.Context, engine.ServiceTask) (string, error) {
	return "healthy", nil
}

func (f *globalRolloutFake) Nodes(context.Context) ([]engine.Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]engine.Node(nil), f.nodes...), nil
}

func globalTask(id, nodeID, generation string) engine.ServiceTask {
	return engine.ServiceTask{
		ID:           id,
		ServiceID:    "svc-global",
		NodeID:       nodeID,
		ContainerID:  "c-" + id,
		State:        "running",
		DesiredState: "running",
		Slot:         0,
		Labels:       map[string]string{"kedgr.operation": generation},
	}
}

// A global service rollout counts healthy Slot==0 tasks per NodeID against the live eligible matching node count read
// on every poll: one healthy node waits for the second, two healthy tasks on the same node count once, a newly joined
// matching node raises the target before rollout finishes, and zero eligible matching nodes fails immediately instead
// of reporting rolled out.
func TestRolloutOfAGlobalServiceWaitsForEachNode(t *testing.T) {
	globalSpec := json.RawMessage(`{"Name":"demo-test-ingress-connector","Mode":{"Global":{}},"TaskTemplate":{"ContainerSpec":{"Image":"cloudflare/cloudflared@sha256:` + strings.Repeat("c", 64) + `"},"Placement":{"Constraints":["node.labels.tier==edge"]}}}`)

	t.Run("waits per node and re-reads nodes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := &globalRolloutFake{
				eventedHealth: newEventedHealth(),
				nodes: []engine.Node{
					{ID: "n1", State: "ready", Availability: "active", Labels: map[string]string{"tier": "edge"}},
					{ID: "n2", State: "ready", Availability: "active", Labels: map[string]string{"tier": "edge"}},
				},
				tasks: []engine.ServiceTask{globalTask("t1", "n1", "op")},
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := goWait(t, ctx, func(ctx context.Context) error {
				_, err := createRole(ctx, &journalFake{}, f, "op", state.Intent{Kind: "create", Role: "connector", Name: "demo-test-ingress-connector", Generation: "op", Desired: globalSpec}, nil, 1, startBudget{limit: 3}, rolloutTiming{})
				return err
			})
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatalf("finished with only 1 of 2 nodes healthy: %v", err)
			default:
			}

			// A second healthy task on the same node n1 still counts as 1 node.
			f.mu.Lock()
			f.tasks = append(f.tasks, globalTask("t1b", "n1", "op"))
			f.mu.Unlock()
			f.send(healthStatus("svc-global"))
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatalf("two healthy tasks on the same node satisfied 2-node rollout: %v", err)
			default:
			}

			// A third eligible matching node joins before n2 becomes healthy: desired rises to 3 (R-C3).
			f.mu.Lock()
			f.nodes = append(f.nodes, engine.Node{ID: "n3", State: "ready", Availability: "active", Labels: map[string]string{"tier": "edge"}})
			f.tasks = append(f.tasks, globalTask("t2", "n2", "op"))
			f.mu.Unlock()
			f.send(healthStatus("svc-global"))
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatalf("finished at 2 healthy nodes after 3rd node joined: %v", err)
			default:
			}

			// Once n3 is also healthy, all 3 nodes are covered and the rollout succeeds.
			f.mu.Lock()
			f.tasks = append(f.tasks, globalTask("t3", "n3", "op"))
			f.mu.Unlock()
			f.send(healthStatus("svc-global"))
			synctest.Wait()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("rollout failed once all nodes healthy: %v", err)
				}
			case <-time.After(testWait):
				t.Fatal("rollout did not finish once all nodes were healthy")
			}
		})
	})

	t.Run("zero matching nodes fails closed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := &globalRolloutFake{
				eventedHealth: newEventedHealth(),
				nodes: []engine.Node{
					{ID: "n1", State: "ready", Availability: "active", Labels: map[string]string{"tier": "edge"}},
				},
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := goWait(t, ctx, func(ctx context.Context) error {
				_, err := createRole(ctx, &journalFake{}, f, "op", state.Intent{Kind: "create", Role: "connector", Name: "demo-test-ingress-connector", Generation: "op", Desired: globalSpec}, nil, 1, startBudget{limit: 3}, rolloutTiming{})
				return err
			})
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatalf("ended before node drained: %v", err)
			default:
			}

			// Drain the only matching node mid-rollout: desired drops to 0 and rollout must fail, never succeed.
			f.mu.Lock()
			f.nodes[0].Availability = "drain"
			f.mu.Unlock()
			f.send(healthStatus("svc-global"))
			synctest.Wait()
			select {
			case err := <-done:
				if err == nil || !errors.Is(err, errNoEligibleGlobalNodes) {
					t.Fatalf("zero-node rollout err = %v, want %v", err, errNoEligibleGlobalNodes)
				}
			case <-time.After(testWait):
				t.Fatal("zero-node global rollout did not fail")
			}
		})
	})
}

type globalStatusEngine struct {
	Engine
	spec  json.RawMessage
	nodes []engine.Node
	tasks []engine.ServiceTask
}

func (e *globalStatusEngine) InspectService(_ context.Context, name string) (engine.ServiceSnapshot, error) {
	return engine.ServiceSnapshot{ID: "conn-global-id", Version: 1, Spec: e.spec}, nil
}

func (e *globalStatusEngine) ServiceTasks(context.Context, string) ([]engine.ServiceTask, error) {
	return append([]engine.ServiceTask(nil), e.tasks...), nil
}

func (e *globalStatusEngine) Nodes(context.Context) ([]engine.Node, error) {
	return append([]engine.Node(nil), e.nodes...), nil
}

// IngressStatus reports Running 2 of 2 for a global connector running healthy Slot==0 tasks on two nodes, and counts
// duplicate healthy tasks on the same node only once.
func TestIngressStatusOfAGlobalConnector(t *testing.T) {
	f := newIngressFixture(t)
	ctx := context.Background()
	seedDeployed(t, f.store, "api", apiBinding())
	f.applyIngress("apply-1", ingressManifest(t, ""))

	binding := state.Binding{App: manifest.ConnectorAppName, Role: "connector", Name: "demo-test-ingress-connector", ServiceID: "conn-global-id"}
	seedDeployed(t, f.store, manifest.ConnectorAppName, binding)

	gen := "op-global"
	spec := json.RawMessage(`{"Name":"demo-test-ingress-connector","Mode":{"Global":{}},"TaskTemplate":{"ContainerSpec":{"Labels":{"kedgr.operation":"` + gen + `"}},"Placement":{"Constraints":["node.labels.tier==edge"]}}}`)
	eng := &globalStatusEngine{
		Engine: f.docker,
		spec:   spec,
		nodes: []engine.Node{
			{ID: "n1", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "a", "tier": "edge"}},
			{ID: "n2", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "b", "tier": "edge"}},
		},
		tasks: []engine.ServiceTask{
			{ID: "t1", ServiceID: "conn-global-id", NodeID: "n1", ContainerID: "c1", State: "running", DesiredState: "running", Slot: 0, Labels: map[string]string{"kedgr.operation": gen}},
			{ID: "t2", ServiceID: "conn-global-id", NodeID: "n2", ContainerID: "c2", State: "running", DesiredState: "running", Slot: 0, Labels: map[string]string{"kedgr.operation": gen}},
		},
	}
	hosts := twoServers{a: &serverHost{name: "a", health: "healthy"}, b: &serverHost{name: "b", health: "healthy"}}
	f.ctrl.Engine, f.ctrl.Hosts = eng, hosts

	status, err := f.ctrl.IngressStatus(ctx)
	if err != nil || len(status.Connector) != 1 || status.Connector[0].Running != 2 || status.Connector[0].Desired != 2 {
		t.Fatalf("connector = %+v, err = %v; want Running 2 of 2", status.Connector, err)
	}
	if hosts.a.callList() == "" || hosts.b.callList() == "" {
		t.Fatalf("expected health checks on both servers, got a=%q b=%q", hosts.a.callList(), hosts.b.callList())
	}

	// Two healthy tasks on the same node count once (1 of 2).
	eng.tasks = []engine.ServiceTask{
		{ID: "t1", ServiceID: "conn-global-id", NodeID: "n1", ContainerID: "c1", State: "running", DesiredState: "running", Slot: 0, Labels: map[string]string{"kedgr.operation": gen}},
		{ID: "t1b", ServiceID: "conn-global-id", NodeID: "n1", ContainerID: "c1b", State: "running", DesiredState: "running", Slot: 0, Labels: map[string]string{"kedgr.operation": gen}},
	}
	status, err = f.ctrl.IngressStatus(ctx)
	if err != nil || len(status.Connector) != 1 || status.Connector[0].Running != 1 || status.Connector[0].Desired != 2 {
		t.Fatalf("duplicate-node connector = %+v, err = %v; want Running 1 of 2", status.Connector, err)
	}
}

// Scaling an every_server connector is refused before planning or admission changes any state, with the exact public
// refusal text, while scaling a replicated connector is not refused by this check.
func TestScaleRefusesEveryServer(t *testing.T) {
	const want = "the connector runs on every matching server; change its placement instead"
	ctx := context.Background()
	admin := Actor{ID: "admin", Admin: true}
	two := 2

	for _, tc := range []struct {
		name  string
		extra string
	}{
		{"all servers", `,"placement":{"every_server":true}`},
		{"labelled", `,"placement":{"every_server":true,"labels":{"tier":"edge"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newIngressFixture(t)
			m := placedIngressManifest(t, "", tc.extra)
			creq, err := connectorRequest(m, Request{}, ingressEnv, true)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(creq.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			op, _, err := f.store.Admit(ctx, state.Admission{RequestID: "seed-every", ActorID: "admin", Kind: "deploy", App: manifest.ConnectorAppName, PublicRequest: json.RawMessage(`{}`)})
			if err != nil {
				t.Fatal(err)
			}
			binding := state.Binding{App: manifest.ConnectorAppName, Role: "connector", Name: "demo-test-ingress-connector", ServiceID: "conn-global-id"}
			if err := f.store.Finish(ctx, op.ID, state.Outcome{State: "succeeded", Release: &state.Release{App: manifest.ConnectorAppName, Digest: "sha256:" + strings.Repeat("c", 64), Manifest: raw, Bindings: []state.Binding{binding}}}); err != nil {
				t.Fatal(err)
			}
			f.calls.reset()

			if _, err := f.ctrl.Plan(ctx, admin, Request{DeployRequest: api.DeployRequest{App: manifest.ConnectorAppName, Kind: "scale", Replicas: &two, DryRun: true}}); err == nil || err.Error() != want || !PublicMessage(err.Error()) {
				t.Fatalf("Plan scale = %v (public=%v), want %q", err, err != nil && PublicMessage(err.Error()), want)
			}
			if _, _, err := f.ctrl.Admit(ctx, admin, Request{DeployRequest: api.DeployRequest{RequestID: "scale-every", App: manifest.ConnectorAppName, Kind: "scale", Replicas: &two}}); err == nil || err.Error() != want || !PublicMessage(err.Error()) {
				t.Fatalf("Admit scale = %v (public=%v), want %q", err, err != nil && PublicMessage(err.Error()), want)
			}
			if _, err := f.store.Active(ctx); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("refused scale left active operation: %v", err)
			}
			if calls := f.calls.all(); len(calls) != 0 {
				t.Fatalf("refused scale touched Docker or Cloudflare: %v", calls)
			}
		})
	}

	// A replicated (unplaced) connector is not refused by the every_server check.
	f := newIngressFixture(t)
	seedDeployed(t, f.store, "api", apiBinding())
	f.applyIngress("apply-replicated", ingressManifest(t, ""))
	if _, err := f.ctrl.Plan(ctx, admin, Request{DeployRequest: api.DeployRequest{App: manifest.ConnectorAppName, Kind: "scale", Replicas: &two, DryRun: true}}); err != nil {
		t.Fatalf("Plan scale on replicated connector unexpectedly failed: %v", err)
	}
}

// clusterNodes fails closed when the engine cannot list nodes instead of inventing a fake single agent node.
func TestClusterNodesFailsClosedWithoutNodeLister(t *testing.T) {
	ctx := context.Background()
	f := &boundFake{}
	c := &Controller{Engine: f, Hosts: hostOf(f)}
	globalSpec := json.RawMessage(`{"Mode":{"Global":{}}}`)
	if n, err := c.serviceDesiredTasks(ctx, globalSpec); !errors.Is(err, errNodesUnavailable) {
		t.Fatalf("serviceDesiredTasks(global) without nodeLister = (%d, %v), want %v", n, err, errNodesUnavailable)
	}
	replicatedSpec := json.RawMessage(`{"Mode":{"Replicated":{"Replicas":2}}}`)
	if n, err := c.serviceDesiredTasks(ctx, replicatedSpec); err != nil || n != 2 {
		t.Fatalf("serviceDesiredTasks(replicated) without nodeLister = (%d, %v), want (2, nil)", n, err)
	}
	withNodes := &Controller{Engine: soleNode(f), Hosts: hostOf(f)}
	if n, err := withNodes.serviceDesiredTasks(ctx, globalSpec); err != nil || n != 1 {
		t.Fatalf("serviceDesiredTasks(global) with nodeLister = (%d, %v), want (1, nil)", n, err)
	}
}
