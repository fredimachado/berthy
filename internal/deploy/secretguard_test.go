package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

func TestGuardSeesAFixedComposeVolume(t *testing.T) {
	for _, tc := range []struct{ file, volume string }{
		{"volumes: {pgdata: {external: true, name: shared-pg}}", "shared-pg"},
		{"volumes: {data: {name: pg-main}}", "pg-main"},
		{"volumes: {ext: {external: true}}", "ext"},
	} {
		t.Run(tc.volume, func(t *testing.T) {
			docker := newComposeDocker()
			docker.volumes = map[string]bool{tc.volume: true}
			c := &Controller{Store: openStore(t), Engine: docker, Hosts: hostOf(docker), Environment: "test"}
			m := composeApp(false)
			a := m.Apps["db"]
			a.Env.Secret = []manifest.SecretVar{{Var: "PASS", Secret: "PASS"}}
			m.Apps["db"] = a
			finding, err := c.GuardSecret(context.Background(), "PASS", &Submitted{Manifest: m, ComposeFiles: map[string]string{"db": tc.file}})
			if err != nil || finding == nil || finding.App != "db" || finding.Volume != tc.volume {
				t.Fatalf("finding: %+v, %v", finding, err)
			}
		})
	}
}

func TestGuardRefusesWhatItCannotEstablish(t *testing.T) {
	docker := newComposeDocker()
	docker.volumes = nil
	c := &Controller{Store: openStore(t), Engine: docker, Hosts: hostOf(docker), Environment: "test"}
	m := composeApp(false)
	a := m.Apps["db"]
	a.Env.Secret = []manifest.SecretVar{{Var: "PASS", Secret: "PASS"}}
	m.Apps["db"] = a
	for _, file := range []string{"", "volumes: [", "include: [other.yml]", "volumes: {data: {name: '$STACK'}}"} {
		_, err := c.GuardSecret(context.Background(), "PASS", &Submitted{Manifest: m, ComposeFiles: map[string]string{"db": file}})
		var refusal Refusal
		if !errors.As(err, &refusal) {
			t.Errorf("file %q: %v", file, err)
		}
	}
}

func TestGuardRefusesAForeignComposeProject(t *testing.T) {
	c := &Controller{Store: openStore(t), Environment: "test"}
	m := composeApp(false)
	a := m.Apps["db"]
	a.Env.Secret = []manifest.SecretVar{{Var: "PASS", Secret: "PASS"}}
	m.Apps["db"] = a
	project := m.ComposeProject("test", "db")
	c.Foreign = func(context.Context) (Foreign, error) {
		return Foreign{Claims: map[state.Claim]bool{{Kind: state.ClaimComposeProject, Name: project}: true}}, nil
	}
	_, err := c.GuardSecret(context.Background(), "PASS", &Submitted{Manifest: m})
	if err == nil || err.Error() != "Compose project name is taken by another project or environment on this server" {
		t.Fatalf("foreign project: %v", err)
	}
}

func TestGuardAllowsAReaderWithNoExistingFixedVolume(t *testing.T) {
	docker := newComposeDocker()
	docker.volumes = map[string]bool{}
	c := &Controller{Store: openStore(t), Engine: docker, Hosts: hostOf(docker), Environment: "test"}
	m := composeApp(false)
	a := m.Apps["db"]
	a.Env.Secret = []manifest.SecretVar{{Var: "PASS", Secret: "PASS"}}
	m.Apps["db"] = a
	finding, err := c.GuardSecret(context.Background(), "PASS", &Submitted{Manifest: m, ComposeFiles: map[string]string{"db": "volumes: {data: {name: absent}}"}})
	if err != nil || finding != nil {
		t.Fatalf("finding: %+v, %v", finding, err)
	}
}

func TestGuardSeesContainersServicesAndLabelledVolumes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		docker *composeDocker
		kind   string
		volume string
	}{
		{"stopped container", &composeDocker{positiveEngine: &positiveEngine{}, containers: []engine.ComposeContainer{{State: "exited"}}}, "compose", ""},
		{"labelled volume", &composeDocker{positiveEngine: &positiveEngine{}, projectVolumes: []string{"project-data"}}, "compose", "project-data"},
		{"image service", &composeDocker{positiveEngine: &positiveEngine{spec: []byte(`{}`)}}, "image", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Controller{Store: openStore(t), Engine: tc.docker, Hosts: hostOf(tc.docker), Environment: "test"}
			m := composeApp(false)
			a := m.Apps["db"]
			a.Kind = tc.kind
			a.Env.Secret = []manifest.SecretVar{{Var: "PASS", Secret: "PASS"}}
			if tc.kind == "image" {
				a.Roles = map[string]manifest.Role{"web": {Service: "existing"}}
			}
			m.Apps["db"] = a
			finding, err := c.GuardSecret(context.Background(), "PASS", &Submitted{Manifest: m})
			if err != nil || finding == nil || finding.App != "db" || finding.Volume != tc.volume {
				t.Fatalf("finding: %+v %v", finding, err)
			}
		})
	}
}

type brokenGuardEngine struct {
	*composeDocker
	fail string
}

func (e *brokenGuardEngine) ComposeContainers(ctx context.Context, p string) ([]engine.ComposeContainer, error) {
	if e.fail == "containers" {
		return nil, errors.New("offline")
	}
	return e.composeDocker.ComposeContainers(ctx, p)
}
func (e *brokenGuardEngine) ProjectVolumes(ctx context.Context, p string) ([]string, error) {
	if e.fail == "projects" {
		return nil, errors.New("offline")
	}
	return e.composeDocker.ProjectVolumes(ctx, p)
}
func (e *brokenGuardEngine) VolumeExists(ctx context.Context, n string) (bool, error) {
	if e.fail == "volumes" {
		return false, errors.New("offline")
	}
	return e.composeDocker.VolumeExists(ctx, n)
}
func (e *brokenGuardEngine) InspectService(ctx context.Context, n string) (engine.ServiceSnapshot, error) {
	if e.fail == "service" {
		return engine.ServiceSnapshot{}, &engine.StatusError{Code: 500}
	}
	return e.composeDocker.InspectService(ctx, n)
}

func TestGuardRefusesFailedInventories(t *testing.T) {
	for _, fail := range []string{"containers", "projects", "volumes", "service", "foreign"} {
		t.Run(fail, func(t *testing.T) {
			docker := &brokenGuardEngine{composeDocker: newComposeDocker(), fail: fail}
			c := &Controller{Store: openStore(t), Engine: docker, Hosts: hostOf(docker), Environment: "test"}
			m := composeApp(false)
			a := m.Apps["db"]
			a.Env.Secret = []manifest.SecretVar{{Var: "PASS", Secret: "PASS"}}
			if fail == "service" {
				a.Kind = "image"
				a.Roles = map[string]manifest.Role{"web": {}}
			}
			m.Apps["db"] = a
			if fail == "foreign" {
				c.Foreign = func(context.Context) (Foreign, error) { return Foreign{}, errors.New("offline") }
			}
			_, err := c.GuardSecret(context.Background(), "PASS", &Submitted{Manifest: m, ComposeFiles: map[string]string{"db": "volumes: {data: {name: shared}}"}})
			var refusal Refusal
			if !errors.As(err, &refusal) || err.Error() != "the state of app db cannot be established, so nothing is generated" {
				t.Fatalf("refusal: %v", err)
			}
		})
	}
}

func TestGuardSeesImageReaderVolumeWithoutDeployment(t *testing.T) {
	docker := newComposeDocker()
	docker.volumes = map[string]bool{"shop-test_data": true}
	c := &Controller{Store: openStore(t), Engine: docker, Hosts: hostOf(docker), Environment: "test"}
	m := manifest.Manifest{Project: "shop", Apps: map[string]manifest.App{"db": {Kind: "image", Env: manifest.Env{Secret: []manifest.SecretVar{{Var: "PASS", Secret: "PASS"}}}, Roles: map[string]manifest.Role{"web": {Volumes: []string{"data:/data"}}}}}}
	finding, err := c.GuardSecret(context.Background(), "PASS", &Submitted{Manifest: m})
	if err != nil || finding == nil || finding.App != "db" || finding.Volume != "shop-test_data" {
		t.Fatalf("finding: %+v, %v", finding, err)
	}
}

func TestGuardInspectsImageRoleServiceName(t *testing.T) {
	for _, tc := range []struct {
		name, override, want string
		inspected            []string
	}{
		{"default", "", "shop-test-db-web", []string{"shop-test-db-web"}},
		{"explicit", "existing-service", "existing-service", []string{"shop-test-db-web", "existing-service"}},
		{"generated with explicit", "existing-service", "shop-test-db-web", []string{"shop-test-db-web"}},
		{"same name", "shop-test-db-web", "shop-test-db-web", []string{"shop-test-db-web"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			docker := &boundFake{}
			docker.add("service-id", json.RawMessage(`{"Name":"`+tc.want+`"}`))
			c := &Controller{Store: openStore(t), Engine: docker, Hosts: hostOf(docker), Environment: "test"}
			m := manifest.Manifest{Project: "shop", Apps: map[string]manifest.App{"db": {Kind: "image", Env: manifest.Env{Secret: []manifest.SecretVar{{Var: "PASS", Secret: "PASS"}}}, Roles: map[string]manifest.Role{"web": {Service: tc.override}}}}}
			finding, err := c.GuardSecret(context.Background(), "PASS", &Submitted{Manifest: m})
			if err != nil || finding == nil || finding.App != "db" || finding.Volume != "" || !reflect.DeepEqual(docker.inspected, tc.inspected) {
				t.Fatalf("finding %+v, inspected %v, error %v", finding, docker.inspected, err)
			}
		})
	}
}

func TestGuardChecksBothImageServiceNamesWhenAbsentOrUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failures map[string]error
		wantErr  bool
	}{
		{"neither exists", nil, false},
		{"generated lookup fails", map[string]error{"shop-test-db-web": &engine.StatusError{Code: 500}}, true},
		{"adoption lookup fails", map[string]error{"existing-service": &engine.StatusError{Code: 500}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			docker := &boundFake{failures: tc.failures}
			c := &Controller{Store: openStore(t), Engine: docker, Hosts: hostOf(docker), Environment: "test"}
			m := manifest.Manifest{Project: "shop", Apps: map[string]manifest.App{"db": {Kind: "image", Env: manifest.Env{Secret: []manifest.SecretVar{{Var: "PASS", Secret: "PASS"}}}, Roles: map[string]manifest.Role{"web": {Service: "existing-service"}}}}}
			finding, err := c.GuardSecret(context.Background(), "PASS", &Submitted{Manifest: m})
			if finding != nil || (err != nil) != tc.wantErr {
				t.Fatalf("finding %+v, error %v", finding, err)
			}
			if tc.wantErr {
				var refusal Refusal
				if !errors.As(err, &refusal) {
					t.Fatalf("error is not a refusal: %v", err)
				}
			}
			want := []string{"shop-test-db-web", "existing-service"}
			if tc.name == "generated lookup fails" {
				want = want[:1]
			}
			if !reflect.DeepEqual(docker.inspected, want) {
				t.Fatalf("inspected %v, want %v", docker.inspected, want)
			}
		})
	}
}

type guardClusterEngine struct {
	*composeDocker
	nodes []engine.Node
}

func (e *guardClusterEngine) Nodes(context.Context) ([]engine.Node, error) { return e.nodes, nil }

type guardClusterHost struct {
	*composeDocker
	unlabelled map[string]bool
}

func (h *guardClusterHost) VolumeExists(ctx context.Context, name string) (bool, error) {
	if h.unlabelled[name] {
		return false, &engine.StatusError{Code: 403, NotKedgrs: true}
	}
	return h.composeDocker.VolumeExists(ctx, name)
}

type guardClusterHosts struct {
	hosts  map[string]Host
	faults map[string]error
	byNode map[string]string
}

func (h *guardClusterHosts) Host(_ context.Context, server string) (Host, error) {
	if err := h.faults[server]; err != nil {
		return nil, err
	}
	host, ok := h.hosts[server]
	if !ok {
		return nil, &engine.UnknownServerError{Server: server}
	}
	return host, nil
}
func (h *guardClusterHosts) Servers(context.Context) ([]string, error) {
	return []string{"a", "b"}, nil
}
func (h *guardClusterHosts) AgentServer() string { return "a" }
func (h *guardClusterHosts) ServerOf(_ context.Context, node string) (string, error) {
	if s, ok := h.byNode[node]; ok {
		return s, nil
	}
	return "", &engine.UnknownServerError{Server: node}
}

// GuardSecret and DeclaredSecrets follow placement: Compose readers check appHost and image volumes check volumeHost,
// and an unreachable worker refuses generation rather than treating resources as absent (council L2 / B3 / A2).
func TestGuardFollowsPlacementForComposeAndImageVolumes(t *testing.T) {
	nodes := []engine.Node{
		{ID: "n1", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "a"}},
		{ID: "n2", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "b"}},
	}
	servers := map[string]manifest.Server{
		"a": {SSH: "ops@10.0.0.5", Address: "10.0.0.5", Agent: true},
		"b": {SSH: "ops@10.0.0.6", Address: "10.0.0.6"},
	}
	worker := "b"
	composeManifest := func() manifest.Manifest {
		return manifest.Manifest{
			Project: "shop",
			Network: "demo",
			Servers: servers,
			Secrets: map[string]manifest.DeclaredSecret{"PASS": {Generate: &manifest.GenerateRule{Format: "hex"}}},
			Apps: map[string]manifest.App{
				"db": {
					Kind:      "compose",
					File:      "compose.yml",
					Placement: &manifest.Placement{Server: &worker},
					Env:       manifest.Env{Secret: []manifest.SecretVar{{Var: "PASS", Secret: "PASS"}}},
				},
			},
		}
	}
	imageManifest := func() manifest.Manifest {
		return manifest.Manifest{
			Project: "shop",
			Network: "demo",
			Servers: servers,
			Secrets: map[string]manifest.DeclaredSecret{"PASS": {Generate: &manifest.GenerateRule{Format: "hex"}}},
			Apps: map[string]manifest.App{
				"db": {
					Kind:  "image",
					Image: "ghcr.io/acme/db",
					Env:   manifest.Env{Secret: []manifest.SecretVar{{Var: "PASS", Secret: "PASS"}}},
					Roles: map[string]manifest.Role{
						"web": {
							Volumes:   []string{"pgdata:/var/lib/postgresql/data"},
							Placement: &manifest.Placement{Server: &worker},
						},
					},
				},
			},
		}
	}

	for _, tc := range []struct {
		name       string
		m          manifest.Manifest
		compose    map[string]string
		workerHost *guardClusterHost
		workerErr  error
		wantApp    string
		wantVol    string
		wantRefuse bool
	}{
		{
			name:       "compose project volume only on worker",
			m:          composeManifest(),
			compose:    map[string]string{"db": "services:\n  db:\n    image: postgres:16\nvolumes:\n  pgdata: {}\n"},
			workerHost: &guardClusterHost{composeDocker: &composeDocker{positiveEngine: &positiveEngine{}, projectVolumes: []string{"shop-test-db_pgdata"}}},
			wantApp:    "db",
			wantVol:    "shop-test-db_pgdata",
		},
		{
			name:       "compose fixed volume only on worker",
			m:          composeManifest(),
			compose:    map[string]string{"db": "volumes: {data: {external: true, name: shared-pg}}"},
			workerHost: &guardClusterHost{composeDocker: &composeDocker{positiveEngine: &positiveEngine{}, volumes: map[string]bool{"shared-pg": true}}},
			wantApp:    "db",
			wantVol:    "shared-pg",
		},
		{
			name:       "compose unlabelled fixed volume only on worker",
			m:          composeManifest(),
			compose:    map[string]string{"db": "volumes: {data: {external: true, name: shared-pg}}"},
			workerHost: &guardClusterHost{composeDocker: newComposeDocker(), unlabelled: map[string]bool{"shared-pg": true}},
			wantApp:    "db",
			wantVol:    "shared-pg",
		},
		{
			name:       "compose stopped container only on worker",
			m:          composeManifest(),
			compose:    map[string]string{"db": "services:\n  db:\n    image: postgres:16\n"},
			workerHost: &guardClusterHost{composeDocker: &composeDocker{positiveEngine: &positiveEngine{}, containers: []engine.ComposeContainer{{State: "exited"}}}},
			wantApp:    "db",
		},
		{
			name:       "image volume only on worker",
			m:          imageManifest(),
			workerHost: &guardClusterHost{composeDocker: &composeDocker{positiveEngine: &positiveEngine{}, volumes: map[string]bool{"shop-test_pgdata": true}}},
			wantApp:    "db",
			wantVol:    "shop-test_pgdata",
		},
		{
			name:       "image unlabelled volume only on worker",
			m:          imageManifest(),
			workerHost: &guardClusterHost{composeDocker: newComposeDocker(), unlabelled: map[string]bool{"shop-test_pgdata": true}},
			wantApp:    "db",
			wantVol:    "shop-test_pgdata",
		},
		{
			name:       "unreachable worker refuses compose reader",
			m:          composeManifest(),
			compose:    map[string]string{"db": "services:\n  db:\n    image: postgres:16\n"},
			workerErr:  &engine.ServerError{Server: "b", Fault: engine.ServerUnreachable},
			wantRefuse: true,
		},
		{
			name:       "unreachable worker refuses image volume reader",
			m:          imageManifest(),
			workerErr:  &engine.ServerError{Server: "b", Fault: engine.ServerUnreachable},
			wantRefuse: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agentDocker := newComposeDocker()
			eng := &guardClusterEngine{composeDocker: agentDocker, nodes: nodes}
			hs := &guardClusterHosts{
				hosts:  map[string]Host{"a": agentDocker},
				faults: map[string]error{},
				byNode: map[string]string{"n1": "a", "n2": "b"},
			}
			if tc.workerErr != nil {
				hs.faults["b"] = tc.workerErr
			} else {
				hs.hosts["b"] = tc.workerHost
			}
			c := &Controller{Store: openStore(t), Engine: eng, Hosts: hs, Environment: "test"}
			sub := Submitted{Manifest: tc.m, ComposeFiles: tc.compose}

			finding, err := c.GuardSecret(context.Background(), "PASS", &sub)
			if tc.wantRefuse {
				var refusal Refusal
				if !errors.As(err, &refusal) || err.Error() != "the state of app db cannot be established, so nothing is generated" {
					t.Fatalf("GuardSecret: finding=%+v err=%v, want refusal", finding, err)
				}
				if _, derr := c.DeclaredSecrets(context.Background(), sub); !errors.As(derr, &refusal) {
					t.Fatalf("DeclaredSecrets: err=%v, want refusal", derr)
				}
				return
			}
			if err != nil || finding == nil || finding.App != tc.wantApp || finding.Volume != tc.wantVol {
				t.Fatalf("GuardSecret: finding=%+v err=%v, want app=%q vol=%q", finding, err, tc.wantApp, tc.wantVol)
			}
			outcomes, derr := c.DeclaredSecrets(context.Background(), sub)
			if derr != nil || len(outcomes) != 1 || outcomes[0].Outcome != api.DeclaredRefuse || outcomes[0].App != tc.wantApp || outcomes[0].Volume != tc.wantVol {
				t.Fatalf("DeclaredSecrets: outcomes=%+v err=%v, want refuse app=%q vol=%q", outcomes, derr, tc.wantApp, tc.wantVol)
			}
		})
	}
}
