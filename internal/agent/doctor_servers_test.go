package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/nodeproto"
)

type doctorServerHost struct {
	nodeDaemon
	infoDelay  time.Duration
	portsDelay time.Duration
}

func (doctorServerHost) Version(context.Context) (engine.DaemonVersion, error) {
	return engine.DaemonVersion{MinAPIVersion: "1.44", APIVersion: "1.47", Arch: "amd64"}, nil
}

func (h doctorServerHost) Info(ctx context.Context) (engine.DaemonInfo, error) {
	if h.infoDelay > 0 {
		timer := time.NewTimer(h.infoDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return engine.DaemonInfo{}, ctx.Err()
		case <-timer.C:
		}
	}
	return engine.DaemonInfo{
		DockerRootDir: "/var/lib/docker",
		LoggingDriver: "json-file",
		Swarm:         engine.SwarmInfo{NodeID: "n1", LocalNodeState: "active", ControlAvailable: true},
	}, nil
}

func (h doctorServerHost) PublishedPorts(ctx context.Context) ([]engine.PublishedPort, error) {
	if h.portsDelay > 0 {
		timer := time.NewTimer(h.portsDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, nil
}

func TestDoctorServersCheckStates(t *testing.T) {
	hello := func(protocol int, nodeID string) string {
		return fmt.Sprintf(`{"protocol":%d,"node_id":%q}`, protocol, nodeID)
	}
	cases := []struct {
		name         string
		register     func(t *testing.T, hs *engine.Hosts)
		nodes        []engine.Node
		wantOK       bool
		wantCritical bool
		wantParts    []string
	}{
		{
			name: "all current is ok",
			register: func(t *testing.T, hs *engine.Hosts) {
				addr := helloNode(t, http.StatusOK, hello(nodeproto.Protocol, "n2"))
				hs.RegisterForTest(engine.Remote{NodeID: "n2", Address: addr, Token: []byte("tok")}, nil)
			},
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", State: "ready", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "api1", Role: "worker", State: "ready"},
			},
			wantOK:       true,
			wantCritical: true,
			wantParts:    []string{"api1 current", "pg agent"},
		},
		{
			name: "behind warns without failing critically",
			register: func(t *testing.T, hs *engine.Hosts) {
				addr := helloNode(t, http.StatusOK, hello(nodeproto.Protocol-1, "n2"))
				hs.RegisterForTest(engine.Remote{NodeID: "n2", Address: addr, Token: []byte("tok")}, nil)
			},
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", State: "ready", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "api1", Role: "worker", State: "ready"},
			},
			wantOK:       false,
			wantCritical: false,
			wantParts:    []string{"api1 behind", "pg agent"},
		},
		{
			name: "unreachable is critical",
			register: func(t *testing.T, hs *engine.Hosts) {
				addr := helloNode(t, http.StatusInternalServerError, `{}`)
				hs.RegisterForTest(engine.Remote{NodeID: "n2", Address: addr, Token: []byte("tok")}, nil)
			},
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", State: "ready", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "api1", Role: "worker", State: "ready"},
			},
			wantOK:       false,
			wantCritical: true,
			wantParts:    []string{"api1 unreachable", "pg agent"},
		},
		{
			name: "refused is critical",
			register: func(t *testing.T, hs *engine.Hosts) {
				addr := helloNode(t, http.StatusUnauthorized, `{}`)
				hs.RegisterForTest(engine.Remote{NodeID: "n2", Address: addr, Token: []byte("tok")}, nil)
			},
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", State: "ready", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "api1", Role: "worker", State: "ready"},
			},
			wantOK:       false,
			wantCritical: true,
			wantParts:    []string{"api1 refused", "pg agent"},
		},
		{
			name: "mismatch is critical",
			register: func(t *testing.T, hs *engine.Hosts) {
				addr := helloNode(t, http.StatusOK, hello(nodeproto.Protocol, "n9"))
				hs.RegisterForTest(engine.Remote{NodeID: "n2", Address: addr, Token: []byte("tok")}, nil)
			},
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", State: "ready", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "api1", Role: "worker", State: "ready"},
			},
			wantOK:       false,
			wantCritical: true,
			wantParts:    []string{"api1 mismatch", "pg agent"},
		},
		{
			name: "unsupported is critical",
			register: func(t *testing.T, hs *engine.Hosts) {
				addr := helloNode(t, http.StatusOK, hello(nodeproto.Protocol+5, "n2"))
				hs.RegisterForTest(engine.Remote{NodeID: "n2", Address: addr, Token: []byte("tok")}, nil)
			},
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", State: "ready", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "api1", Role: "worker", State: "ready"},
			},
			wantOK:       false,
			wantCritical: true,
			wantParts:    []string{"api1 unsupported", "pg agent"},
		},
		{
			name:     "unregistered is critical",
			register: func(*testing.T, *engine.Hosts) {},
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", State: "ready", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "api1", Role: "worker", State: "ready"},
			},
			wantOK:       false,
			wantCritical: true,
			wantParts:    []string{"api1 unregistered", "pg agent"},
		},
		{
			name: "behind plus fault is critical",
			register: func(t *testing.T, hs *engine.Hosts) {
				a2 := helloNode(t, http.StatusOK, hello(nodeproto.Protocol-1, "n2"))
				a3 := helloNode(t, http.StatusInternalServerError, `{}`)
				hs.RegisterForTest(engine.Remote{NodeID: "n2", Address: a2, Token: []byte("tok")}, nil)
				hs.RegisterForTest(engine.Remote{NodeID: "n3", Address: a3, Token: []byte("tok")}, nil)
			},
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", State: "ready", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "api1", Role: "worker", State: "ready"},
				{ID: "n3", Hostname: "api2", Role: "worker", State: "ready"},
			},
			wantOK:       false,
			wantCritical: true,
			wantParts:    []string{"api1 behind", "api2 unreachable", "pg agent"},
		},
		{
			name: "down member with current hello is critical",
			register: func(t *testing.T, hs *engine.Hosts) {
				addr := helloNode(t, http.StatusOK, hello(nodeproto.Protocol, "n2"))
				hs.RegisterForTest(engine.Remote{NodeID: "n2", Address: addr, Token: []byte("tok")}, nil)
			},
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", State: "ready", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "api1", Role: "worker", State: "down"},
			},
			wantOK:       false,
			wantCritical: true,
			wantParts:    []string{"api1 down (current)", "pg agent"},
		},
	}

	_ = netip.AddrPort{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs, err := engine.HostsOf("pg", map[string]engine.Host{"pg": doctorServerHost{nodeDaemon: nodeDaemon{node: "n1"}}})
			if err != nil {
				t.Fatal(err)
			}
			tc.register(t, hs)
			e := engine.Assemble(&serverCluster{nodes: tc.nodes}, hs)
			h := HandlerWithMetrics(monitoringConfig(""), e, nil)
			w := serveRequest(t, h, http.MethodGet, "/v1/projects/demo/environments/lab/doctor", monitoringToken("a"))
			if w.Code != http.StatusOK {
				t.Fatalf("doctor: %d %s", w.Code, w.Body.String())
			}
			var report api.DoctorReport
			if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
				t.Fatalf("decode doctor: %v", err)
			}
			var got *api.Check
			for i := range report.Checks {
				if report.Checks[i].Name == "servers" {
					got = &report.Checks[i]
					break
				}
			}
			if got == nil {
				t.Fatalf("servers check missing from doctor report: %+v", report.Checks)
			}
			if got.OK != tc.wantOK || got.Critical != tc.wantCritical {
				t.Errorf("servers check = %+v, want OK=%v Critical=%v", *got, tc.wantOK, tc.wantCritical)
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(got.Detail, part) {
					t.Errorf("servers detail %q missing %q", got.Detail, part)
				}
			}
		})
	}
}

type ctxCheckingCluster struct {
	serverCluster
	sawDeadline bool
	sawErr      error
}

func (c *ctxCheckingCluster) Nodes(ctx context.Context) ([]engine.Node, error) {
	_, c.sawDeadline = ctx.Deadline()
	c.sawErr = ctx.Err()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.serverCluster.Nodes(ctx)
}

func TestDoctorServersCheckUsesFreshBoundedContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := doctorServerHost{
			nodeDaemon: nodeDaemon{node: "n1"},
			infoDelay:  1 * time.Second,
			portsDelay: 4500 * time.Millisecond,
		}
		hs, err := engine.HostsOf("pg", map[string]engine.Host{"pg": host})
		if err != nil {
			t.Fatal(err)
		}
		cl := &ctxCheckingCluster{
			serverCluster: serverCluster{
				nodes: []engine.Node{{ID: "n1", Hostname: "pg", Role: "manager", State: "ready", ManagerReachability: "reachable"}},
			},
		}
		e := engine.Assemble(cl, hs)
		h := HandlerWithMetrics(monitoringConfig(""), e, nil)
		w := serveRequest(t, h, http.MethodGet, "/v1/projects/demo/environments/lab/doctor", monitoringToken("a"))
		if w.Code != http.StatusOK {
			t.Fatalf("doctor: %d %s", w.Code, w.Body.String())
		}
		var report api.DoctorReport
		if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
			t.Fatalf("decode doctor: %v", err)
		}
		var got *api.Check
		for i := range report.Checks {
			if report.Checks[i].Name == "servers" {
				got = &report.Checks[i]
				break
			}
		}
		if got == nil {
			t.Fatalf("servers check missing: %+v", report.Checks)
		}
		if !got.OK || got.Detail != "pg agent" {
			t.Fatalf("servers check = %+v, want OK with detail 'pg agent' (ctx err=%v deadline=%v)", *got, cl.sawErr, cl.sawDeadline)
		}
		if !cl.sawDeadline {
			t.Fatal("serversDoctorCheck ran without a bounded context deadline")
		}
		wantBudget := readTimeout +
			max(doctorIngressTimeout+doctorComposeTimeout, credentialDoctorTimeout) +
			doctorPeerTimeout + driftTimeout + doctorLogTimeout +
			hostDoctorTimeout + 5*time.Second + doctorResponseMargin
		if DoctorRequestTimeout < wantBudget {
			t.Fatalf("DoctorRequestTimeout = %s, want >= %s to include servers check", DoctorRequestTimeout, wantBudget)
		}
	})
}
