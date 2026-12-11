package deploy

import (
	"context"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/state"
)

// claimServer is one server's Docker in claimServers: the volumes it holds, and the number of containers of each Compose
// project on it.
type claimServer struct {
	*positiveEngine
	volumes  map[string]bool
	projects map[string]int
}

func (s *claimServer) VolumeExists(_ context.Context, name string) (bool, error) {
	return s.volumes[name], nil
}
func (s *claimServer) ComposeContainers(_ context.Context, project string) ([]engine.ComposeContainer, error) {
	out := make([]engine.ComposeContainer, s.projects[project])
	for i := range out {
		out[i] = engine.ComposeContainer{ID: project, Service: "db", State: "running"}
	}
	return out, nil
}

// claimServers is servers a (the agent's, on pullNodeA) and b (pullNodeB). A server in faults answers that error.
type claimServers struct {
	by     map[string]*claimServer
	faults map[string]error
}

func (p *claimServers) Host(_ context.Context, server string) (Host, error) {
	if err := p.faults[server]; err != nil {
		return nil, err
	}
	if s, ok := p.by[server]; ok {
		return s, nil
	}
	return nil, &engine.UnknownServerError{Server: server}
}
func (p *claimServers) Servers(context.Context) ([]string, error) { return []string{"a", "b"}, nil }
func (p *claimServers) AgentServer() string                       { return "a" }
func (p *claimServers) ServerOf(_ context.Context, node string) (string, error) {
	if node == pullNodeB {
		return "b", nil
	}
	return "a", nil
}

// A volume or Compose project claim is absent only when every server confirms it: no volume of that name, or no
// container of that project (4c, S35-8). One server that holds it, or that cannot answer, keeps the claim.
func TestClaimAbsentOnlyWhenEveryHostAgrees(t *testing.T) {
	volume := state.Claim{Kind: state.ClaimVolume, Name: "demo-test_data"}
	project := state.Claim{Kind: state.ClaimComposeProject, Name: "demo-test-db"}
	for _, tc := range []struct {
		name   string
		on     map[string]bool // whether b holds the volume and runs the project
		fault  error
		absent bool
	}{
		{"b holds them", map[string]bool{"b": true}, nil, false},
		{"no server holds them", nil, nil, true},
		{"b unreachable", nil, &engine.ServerError{Server: "b", Fault: engine.ServerUnreachable}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs := &claimServers{faults: map[string]error{}, by: map[string]*claimServer{}}
			for _, s := range []string{"a", "b"} {
				held := tc.on[s]
				count := 0
				if held {
					count = 1
				}
				hs.by[s] = &claimServer{positiveEngine: &positiveEngine{}, volumes: map[string]bool{volume.Name: held}, projects: map[string]int{project.Name: count}}
			}
			if tc.fault != nil {
				hs.faults["b"] = tc.fault
			}
			e := &placementEngine{positiveEngine: &positiveEngine{}, nodes: []engine.Node{
				readyNode(pullNodeA, "host-a", map[string]string{"kedgr.server": "a"}),
				readyNode(pullNodeB, "host-b", map[string]string{"kedgr.server": "b"}),
			}}
			c := &Controller{Store: openStore(t), Engine: e, Hosts: hs, Environment: "test"}
			gone := c.absentClaims(context.Background(), []state.Claim{volume, project})
			want := 0
			if tc.absent {
				want = 2
			}
			if len(gone) != want {
				t.Fatalf("absent %v, want %d of the volume and project claims", gone, want)
			}
		})
	}
}
