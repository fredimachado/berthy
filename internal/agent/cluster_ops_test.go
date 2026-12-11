package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/metrics"
	"kedgr/internal/monitor"
	"kedgr/internal/nodeproto"
	"kedgr/internal/state"
)

type opsHost struct {
	nodeDaemon
	root      string
	diskCalls *atomic.Int32
}

func (h opsHost) Info(context.Context) (engine.DaemonInfo, error) {
	return engine.DaemonInfo{DockerRootDir: h.root}, nil
}

func (h opsHost) DiskUsage(context.Context) (api.DockerDisk, error) {
	if h.diskCalls != nil {
		h.diskCalls.Add(1)
	}
	return api.DockerDisk{}, nil
}

func TestServerCheckStates(t *testing.T) {
	hello := func(protocol int, nodeID string) string {
		return fmt.Sprintf(`{"protocol":%d,"node_id":%q}`, protocol, nodeID)
	}
	registered := map[string]netip.AddrPort{
		"n2": helloNode(t, http.StatusOK, hello(nodeproto.Protocol, "n2")),
		"n3": helloNode(t, http.StatusOK, hello(nodeproto.Protocol-1, "n3")),
		"n4": helloNode(t, http.StatusUnauthorized, `{"fault":"token"}`),
		"n5": helloNode(t, http.StatusOK, hello(nodeproto.Protocol, "n9")),
		"n6": helloNode(t, http.StatusOK, hello(nodeproto.Protocol+5, "n6")),
		"n7": helloNode(t, http.StatusInternalServerError, `{}`),
	}
	nodes := []engine.Node{
		{ID: "n1", Hostname: "pg", Role: "manager", ManagerReachability: "reachable"},
		{ID: "n2", Hostname: "cur", Role: "worker"},
		{ID: "n3", Hostname: "old", Role: "worker"},
		{ID: "n4", Hostname: "ref", Role: "worker"},
		{ID: "n5", Hostname: "mis", Role: "worker"},
		{ID: "n6", Hostname: "uns", Role: "worker"},
		{ID: "n7", Hostname: "unr", Role: "worker"},
	}
	hs, err := engine.HostsOf("pg", map[string]engine.Host{"pg": opsHost{nodeDaemon: nodeDaemon{node: "n1"}}})
	if err != nil {
		t.Fatal(err)
	}
	for id, addr := range registered {
		hs.RegisterForTest(engine.Remote{NodeID: id, Address: addr, Token: []byte("node-token")}, nil)
	}
	sh, f, _, _ := clusterRouteFile(t)
	f.Server = "pg"
	sh.Engine = engine.Assemble(&serverCluster{nodes: nodes}, hs)
	sh.Collector = sampledCollector(t, metrics.Host{Mounts: []metrics.Mount{{Path: "/", Total: 2 << 30, Available: 1 << 30}}}, nil)
	h := openClusterRouteHost(t, sh, f)

	byName := map[string]monitor.Check{}
	for _, ch := range h.cluster.checks(context.Background()) {
		byName[ch.Name()] = ch
	}
	want := map[string]monitor.Result{
		"server:cur": {State: monitor.OK, Detail: "current"},
		"server:old": {State: monitor.Warning, Detail: "node one protocol behind; upgrade it with kedgr setup"},
		"server:ref": {State: monitor.Critical, Detail: "server ref refused the agent's node token"},
		"server:mis": {State: monitor.Critical, Detail: "server mis answers as another node"},
		"server:uns": {State: monitor.Critical, Detail: "server uns runs a node this agent does not support"},
		"server:unr": {State: monitor.Critical, Detail: "server unr is unreachable"},
	}
	for name, wantRes := range want {
		ch, ok := byName[name]
		if !ok {
			t.Fatalf("missing cluster check %q (have %v)", name, sortedCheckNames(byName))
		}
		if ch.Interval() != 30*time.Second || ch.Failures() != 2 {
			t.Errorf("%s interval=%s failures=%d, want 30s and 2", name, ch.Interval(), ch.Failures())
		}
		got := ch.Run(context.Background())
		if got != wantRes {
			t.Errorf("%s = %+v, want %+v", name, got, wantRes)
		}
	}
	if _, ok := byName["server:pg"]; ok {
		t.Error("agent's own server should not have a server:<name> check")
	}

	// Persisted check rows report each check's own server name instead of the agent's hostname.
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	for _, row := range []state.CheckState{
		{Name: "server:cur", State: monitor.OK, Detail: "current", Since: now},
		{Name: "disk:/", State: monitor.OK, Detail: "50.0% bytes used", Since: now},
		{Name: "disk:cur:/", State: monitor.OK, Detail: "40.0% bytes used", Since: now},
		{Name: "swarm_managers", State: monitor.OK, Detail: "1 Swarm manager reachable", Since: now},
	} {
		if err := h.cluster.store.PutCheck(context.Background(), row); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := h.cluster.CheckRows(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rowServer := map[string]string{}
	for _, r := range rows {
		rowServer[r.Name] = r.Server
	}
	for name, wantSrv := range map[string]string{
		"server:cur":     "cur",
		"disk:/":         "pg",
		"disk:cur:/":     "cur",
		"swarm_managers": "",
	} {
		if rowServer[name] != wantSrv {
			t.Errorf("CheckRows[%q].Server = %q, want %q", name, rowServer[name], wantSrv)
		}
	}
}

func TestSwarmManagersCheck(t *testing.T) {
	cases := []struct {
		name      string
		nodes     []engine.Node
		wantState string
		wantText  string
	}{
		{
			name: "1 reachable manager is ok",
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "api1", Role: "worker"},
			},
			wantState: monitor.OK,
		},
		{
			name: "2 reachable managers warn",
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "m2", Role: "manager", ManagerReachability: "reachable"},
			},
			wantState: monitor.Warning,
			wantText:  "an even number of managers does not add fault tolerance",
		},
		{
			name: "3 managers with one unreachable is critical",
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "m2", Role: "manager", ManagerReachability: "reachable"},
				{ID: "n3", Hostname: "m3", Role: "manager", ManagerReachability: "unreachable"},
			},
			wantState: monitor.Critical,
		},
		{
			name: "3 reachable managers is ok",
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "m2", Role: "manager", ManagerReachability: "reachable"},
				{ID: "n3", Hostname: "m3", Role: "manager", ManagerReachability: "reachable"},
			},
			wantState: monitor.OK,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs, err := engine.HostsOf("pg", map[string]engine.Host{"pg": opsHost{nodeDaemon: nodeDaemon{node: "n1"}}})
			if err != nil {
				t.Fatal(err)
			}
			sh, f, _, _ := clusterRouteFile(t)
			f.Server = "pg"
			sh.Engine = engine.Assemble(&serverCluster{nodes: tc.nodes}, hs)
			sh.Collector = sampledCollector(t, metrics.Host{Mounts: []metrics.Mount{{Path: "/", Total: 2 << 30, Available: 1 << 30}}}, nil)
			h := openClusterRouteHost(t, sh, f)

			var check monitor.Check
			for _, ch := range h.cluster.checks(context.Background()) {
				if ch.Name() == "swarm_managers" {
					check = ch
					break
				}
			}
			if check == nil {
				t.Fatal("swarm_managers check missing")
			}
			got := check.Run(context.Background())
			if got.State != tc.wantState {
				t.Fatalf("swarm_managers = %+v, want state %q", got, tc.wantState)
			}
			if tc.wantText != "" && got.Detail != tc.wantText {
				t.Fatalf("swarm_managers detail = %q, want %q", got.Detail, tc.wantText)
			}
		})
	}
}

func TestDiskCheckNamesKeepTheAgentServers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer synctest.Wait()
		defer cancel()

		agentCol := metrics.New(fixedHost{metrics.Host{Mounts: []metrics.Mount{
			{Path: "/", Total: 10 << 30, Available: 8 << 30},
			{Path: "/data", Total: 10 << 30, Available: 7 << 30},
		}}}, nilDocker{})
		remoteCol := metrics.New(fixedHost{metrics.Host{Mounts: []metrics.Mount{
			{Path: "/", Total: 10 << 30, Available: 500 << 20}, // 95% used -> critical
			{Path: "/var", Total: 10 << 30, Available: 8 << 30},
		}}}, nilDocker{})
		go agentCol.Run(ctx)
		go remoteCol.Run(ctx)
		synctest.Wait()

		nodes := []engine.Node{
			{ID: "n1", Hostname: "pg", Role: "manager", ManagerReachability: "reachable"},
			{ID: "n2", Hostname: "api1", Role: "worker"},
		}
		hs, err := engine.HostsOf("pg", map[string]engine.Host{"pg": opsHost{nodeDaemon: nodeDaemon{node: "n1"}}})
		if err != nil {
			t.Fatal(err)
		}
		sh, f, _, _ := clusterRouteFile(t)
		f.Server = "pg"
		sh.Engine = engine.Assemble(&serverCluster{nodes: nodes}, hs)
		sh.Collector = agentCol
		sh.Collectors = map[string]*metrics.Collector{"n2": remoteCol}
		h := openClusterRouteHost(t, sh, f)

		byName := map[string]monitor.Check{}
		for _, ch := range h.cluster.checks(context.Background()) {
			byName[ch.Name()] = ch
		}
		for _, want := range []string{"disk:/", "disk:/data", "disk:api1:/", "disk:api1:/var"} {
			if _, ok := byName[want]; !ok {
				t.Fatalf("missing disk check %q (have %v)", want, sortedCheckNames(byName))
			}
		}
		for _, forbidden := range []string{"disk:pg:/", "disk:pg:/data"} {
			if _, ok := byName[forbidden]; ok {
				t.Errorf("agent server's disk check was prefixed as %q", forbidden)
			}
		}
		if res := byName["disk:/"].Run(context.Background()); res.State != monitor.OK {
			t.Errorf("agent disk:/ = %+v, want ok", res)
		}
		if res := byName["disk:api1:/"].Run(context.Background()); res.State != monitor.Critical {
			t.Errorf("remote disk:api1:/ = %+v, want critical from remote collector", res)
		}
	})
}

type flakyNodesCluster struct {
	engine.Cluster
	mu    sync.Mutex
	nodes []engine.Node
	err   error
}

func (c *flakyNodesCluster) Nodes(context.Context) ([]engine.Node, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	return c.nodes, nil
}

func TestClusterChecksInventoryFailurePreservesServerAlerts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer synctest.Wait()
		defer cancel()

		agentCol := metrics.New(fixedHost{metrics.Host{Mounts: []metrics.Mount{
			{Path: "/", Total: 10 << 30, Available: 8 << 30},
		}}}, nilDocker{})
		remoteCol := metrics.New(fixedHost{metrics.Host{Mounts: []metrics.Mount{
			{Path: "/", Total: 10 << 30, Available: 500 << 20},
		}}}, nilDocker{})
		go agentCol.Run(ctx)
		go remoteCol.Run(ctx)
		synctest.Wait()

		cl := &flakyNodesCluster{
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", State: "ready", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "api1", Role: "worker", State: "ready"},
			},
		}
		hs, err := engine.HostsOf("pg", map[string]engine.Host{"pg": opsHost{nodeDaemon: nodeDaemon{node: "n1"}}})
		if err != nil {
			t.Fatal(err)
		}
		dialFail := func(context.Context) (net.Conn, error) {
			return nil, errors.New("connection refused")
		}
		hs.RegisterForTest(engine.Remote{NodeID: "n2", Address: netip.MustParseAddrPort("127.0.0.1:7711"), Token: []byte("tok")}, dialFail)

		sh, f, _, _ := clusterRouteFile(t)
		f.Server = "pg"
		sh.Engine = engine.Assemble(cl, hs)
		sh.Collector = agentCol
		sh.Collectors = map[string]*metrics.Collector{"n2": remoteCol}
		h := openClusterRouteHost(t, sh, f)

		// First build succeeds and includes server:api1 and disk:api1:/.
		initial := h.cluster.checks(ctx)
		byName := map[string]monitor.Check{}
		for _, ch := range initial {
			byName[ch.Name()] = ch
		}
		if _, ok := byName["server:api1"]; !ok {
			t.Fatalf("initial checks missing server:api1: %v", sortedCheckNames(byName))
		}
		if _, ok := byName["disk:api1:/"]; !ok {
			t.Fatalf("initial checks missing disk:api1:/: %v", sortedCheckNames(byName))
		}

		// Record a persisted critical state for server:api1, then simulate a failed inventory read on rebuild.
		m := &monitor.Monitor{
			Store:    h.cluster.store,
			CheckSet: h.cluster.checkSet,
		}
		go m.Run(ctx)
		synctest.Wait()

		// Advance past 2 failures (2 * 30s) so server:api1 becomes critical in the store.
		<-time.After(65 * time.Second)
		synctest.Wait()

		stored, err := h.cluster.store.Checks(ctx)
		if err != nil {
			t.Fatal(err)
		}
		foundCrit := false
		for _, st := range stored {
			if st.Name == "server:api1" && st.State == "critical" {
				foundCrit = true
			}
		}
		if !foundCrit {
			t.Fatalf("expected persisted critical state for server:api1 before inventory failure, got %+v", stored)
		}

		// Now fail Swarm inventory reads and trigger a monitor rebuild.
		cl.mu.Lock()
		cl.err = errors.New("swarm manager unavailable")
		cl.mu.Unlock()

		m.Kick()
		<-time.After(6 * time.Second)
		synctest.Wait()

		after, err := h.cluster.store.Checks(ctx)
		if err != nil {
			t.Fatal(err)
		}
		stillCrit := false
		for _, st := range after {
			if st.Name == "server:api1" && st.State == "critical" {
				stillCrit = true
			}
		}
		if !stillCrit {
			t.Fatalf("inventory failure during rebuild erased server:api1 alert; store has %+v", after)
		}
		if got, complete := h.cluster.checkSet(ctx); complete || len(got) == 0 {
			t.Fatalf("checkSet() during inventory failure = (%d checks, complete=%v), want partial non-empty set", len(got), complete)
		}
	})
}

func TestClusterColdStartDuringInventoryOutageMonitorsLocalDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer synctest.Wait()
		defer cancel()

		agentCol := metrics.New(fixedHost{metrics.Host{Mounts: []metrics.Mount{
			{Path: "/", Total: 10 << 30, Available: 200 << 20},
		}}}, nilDocker{})
		remoteCol := metrics.New(fixedHost{metrics.Host{Mounts: []metrics.Mount{
			{Path: "/", Total: 10 << 30, Available: 8 << 30},
		}}}, nilDocker{})
		go agentCol.Run(ctx)
		go remoteCol.Run(ctx)
		synctest.Wait()

		cl := &flakyNodesCluster{
			nodes: []engine.Node{
				{ID: "n1", Hostname: "pg", Role: "manager", State: "ready", ManagerReachability: "reachable"},
				{ID: "n2", Hostname: "api1", Role: "worker", State: "ready"},
			},
			err: errors.New("swarm manager unavailable"),
		}
		hs, err := engine.HostsOf("pg", map[string]engine.Host{"pg": opsHost{nodeDaemon: nodeDaemon{node: "n1"}}})
		if err != nil {
			t.Fatal(err)
		}
		dialFail := func(context.Context) (net.Conn, error) {
			return nil, errors.New("connection refused")
		}
		hs.RegisterForTest(engine.Remote{NodeID: "n2", Address: netip.MustParseAddrPort("127.0.0.1:7711"), Token: []byte("tok")}, dialFail)

		sh, f, _, _ := clusterRouteFile(t)
		f.Server = "pg"
		sh.Engine = engine.Assemble(cl, hs)
		sh.Collector = agentCol
		sh.Collectors = map[string]*metrics.Collector{"n2": remoteCol}
		h := openClusterRouteHost(t, sh, f)

		// Pre-seed a persisted remote server alert from before restart.
		if err := h.cluster.store.PutCheck(ctx, state.CheckState{
			Name:   "server:api1",
			State:  monitor.Critical,
			Detail: "server api1 is unreachable",
			Since:  time.Now().Add(-5 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}

		// Cold-start the cluster monitor while Swarm node list is failing.
		h.cluster.Start(ctx)
		synctest.Wait()

		// Advance past one local check interval: local disk and memory checks must exist and run,
		// while the persisted remote server:api1 state is preserved.
		<-time.After(5 * time.Second)
		synctest.Wait()

		stored, err := h.cluster.store.Checks(ctx)
		if err != nil {
			t.Fatal(err)
		}
		byName := map[string]state.CheckState{}
		for _, st := range stored {
			byName[st.Name] = st
		}
		if _, ok := byName["disk:/"]; !ok {
			t.Fatalf("cold start during inventory outage did not install local disk:/ check; store has %+v", stored)
		}
		if _, ok := byName["memory"]; !ok {
			t.Fatalf("cold start during inventory outage did not install local memory check; store has %+v", stored)
		}
		if st, ok := byName["server:api1"]; !ok || st.State != monitor.Critical {
			t.Fatalf("cold start during inventory outage dropped persisted server:api1 state; store has %+v", stored)
		}

		// Once inventory recovers, the short retry installs remote checks too.
		cl.mu.Lock()
		cl.err = nil
		cl.mu.Unlock()
		<-time.After(6 * time.Second)
		synctest.Wait()

		recovered, err := h.cluster.store.Checks(ctx)
		if err != nil {
			t.Fatal(err)
		}
		recByName := map[string]state.CheckState{}
		for _, st := range recovered {
			recByName[st.Name] = st
		}
		if _, ok := recByName["disk:api1:/"]; !ok {
			t.Fatalf("after inventory recovery, disk:api1:/ was not installed; store has %+v", recovered)
		}
	})
}

type countingCluster struct {
	engine.Cluster
	nodes []engine.Node
	calls atomic.Int32
}

func (c *countingCluster) Nodes(context.Context) ([]engine.Node, error) {
	c.calls.Add(1)
	return c.nodes, nil
}

type hostWithCPU struct {
	cpus   uint64
	mounts []metrics.Mount
}

func (h hostWithCPU) Read(context.Context) metrics.Host {
	n := h.cpus
	return metrics.Host{CPUCount: &n, Mounts: h.mounts}
}

func TestStatsServerParameter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer synctest.Wait()
		defer cancel()

		dialRemote := func(context.Context) (net.Conn, error) {
			client, server := net.Pipe()
			go func() {
				defer server.Close()
				r, err := http.ReadRequest(bufio.NewReader(server))
				if err != nil {
					return
				}
				_ = r.Body.Close()
				var body string
				switch {
				case r.URL.Path == nodeproto.HelloPath:
					body = fmt.Sprintf(`{"protocol":%d,"node_id":"n2"}`, nodeproto.Protocol)
				case strings.HasSuffix(r.URL.Path, "/system/df"):
					body = `{"LayersSize":4242,"Images":[{"Id":"img1","Size":100}],"Containers":[],"Volumes":[]}`
				default:
					_, _ = fmt.Fprint(server, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n")
					return
				}
				_, _ = fmt.Fprintf(server, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
			}()
			return client, nil
		}

		agentCol := metrics.New(hostWithCPU{cpus: 1, mounts: []metrics.Mount{{Path: "/", Total: 10 << 30, Available: 8 << 30}}}, statsDocker{id: "c-a", mem: 10})
		remoteCol := metrics.New(hostWithCPU{cpus: 4, mounts: []metrics.Mount{{Path: "/", Total: 20 << 30, Available: 15 << 30}}}, statsDocker{id: "c-b", mem: 20})
		go agentCol.Run(ctx)
		go remoteCol.Run(ctx)
		synctest.Wait()

		cl := &countingCluster{nodes: []engine.Node{
			{ID: "n1", Hostname: "a", Role: "manager", ManagerReachability: "reachable"},
			{ID: "n2", Hostname: "b", Role: "worker"},
		}}
		var agentDiskCalls atomic.Int32
		hs, err := engine.HostsOf("a", map[string]engine.Host{"a": opsHost{nodeDaemon: nodeDaemon{node: "n1"}, diskCalls: &agentDiskCalls}})
		if err != nil {
			t.Fatal(err)
		}
		hs.RegisterForTest(engine.Remote{
			NodeID:  "n2",
			Address: netip.MustParseAddrPort("127.0.0.1:7711"),
			Token:   []byte("node-token"),
		}, dialRemote)
		remote := map[string]*metrics.Collector{"n2": remoteCol}
		h := newDeploymentHandler(monitoringConfig(""), engine.Assemble(cl, hs), agentCol, nil, nil, nil, nil, newLimits(), nil, nil, remote)

		// Invalid server names and malformed query strings return 400 BEFORE any Docker call.
		for _, path := range []string{
			"/v1/projects/demo/environments/lab/stats?server=../x",
			"/v1/projects/demo/environments/lab/stats?server=",
			"/v1/projects/demo/environments/lab/stats?server=%ZZ",
			"/v1/projects/demo/environments/lab/stats?server=a&server=b",
			"/v1/projects/demo/environments/lab/df?server=../x",
			"/v1/projects/demo/environments/lab/df?server=",
			"/v1/projects/demo/environments/lab/df?server=%ZZ",
			"/v1/projects/demo/environments/lab/df?server=a&server=b",
		} {
			beforeNodes := cl.calls.Load()
			beforeDisk := agentDiskCalls.Load()
			w := serveRequest(t, h, http.MethodGet, path, monitoringToken("a"))
			if w.Code != http.StatusBadRequest {
				t.Errorf("GET %s: status %d (%s), want 400", path, w.Code, w.Body.String())
			}
			if cl.calls.Load() != beforeNodes || agentDiskCalls.Load() != beforeDisk {
				t.Errorf("GET %s called Docker (nodes +%d, disk +%d) on invalid query", path, cl.calls.Load()-beforeNodes, agentDiskCalls.Load()-beforeDisk)
			}
		}

		// Unknown server returns 404 "unknown server".
		for _, path := range []string{
			"/v1/projects/demo/environments/lab/stats?server=ghost",
			"/v1/projects/demo/environments/lab/df?server=ghost",
		} {
			w := serveRequest(t, h, http.MethodGet, path, monitoringToken("a"))
			if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "unknown server") {
				t.Errorf("GET %s: status %d (%s), want 404 unknown server", path, w.Code, w.Body.String())
			}
		}

		// stats?server=b returns b's host metrics and only b's containers.
		w := serveRequest(t, h, http.MethodGet, "/v1/projects/demo/environments/lab/stats?server=b", monitoringToken("a"))
		var sample metrics.Sample
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &sample) != nil {
			t.Fatalf("stats?server=b: %d %s", w.Code, w.Body.String())
		}
		if sample.Host.CPUCount == nil || *sample.Host.CPUCount != 4 {
			t.Errorf("stats?server=b CPUCount = %v, want 4", sample.Host.CPUCount)
		}
		if len(sample.Containers) != 1 || sample.Containers[0].ID != "c-b" || sample.Containers[0].Server != "b" {
			t.Errorf("stats?server=b containers = %+v, want only c-b on b", sample.Containers)
		}

		// stats?server=a returns a's host metrics and only a's containers.
		w = serveRequest(t, h, http.MethodGet, "/v1/projects/demo/environments/lab/stats?server=a", monitoringToken("a"))
		sample = metrics.Sample{}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &sample) != nil {
			t.Fatalf("stats?server=a: %d %s", w.Code, w.Body.String())
		}
		if sample.Host.CPUCount == nil || *sample.Host.CPUCount != 1 {
			t.Errorf("stats?server=a CPUCount = %v, want 1", sample.Host.CPUCount)
		}
		if len(sample.Containers) != 1 || sample.Containers[0].ID != "c-a" || sample.Containers[0].Server != "a" {
			t.Errorf("stats?server=a containers = %+v, want only c-a on a", sample.Containers)
		}

		// df?server=b returns b's mounts and b's remote DiskUsage.
		w = serveRequest(t, h, http.MethodGet, "/v1/projects/demo/environments/lab/df?server=b", monitoringToken("a"))
		var du api.DiskUsage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &du) != nil {
			t.Fatalf("df?server=b: %d %s", w.Code, w.Body.String())
		}
		if du.HostStatus != "available" || len(du.Host) != 1 || du.Host[0].Total != 20<<30 {
			t.Errorf("df?server=b host = %+v (status %q), want b's 20 GiB mount", du.Host, du.HostStatus)
		}
		if du.DockerStatus != "available" || du.Docker.LayersSize != 4242 {
			t.Errorf("df?server=b docker = %+v (status %q), want LayersSize 4242", du.Docker, du.DockerStatus)
		}
	})
}

func sortedCheckNames(m map[string]monitor.Check) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestServerCheckAlertsDownAndRecovered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var fail atomic.Bool
		fail.Store(true)
		dialNode := func(context.Context) (net.Conn, error) {
			client, server := net.Pipe()
			go func() {
				defer server.Close()
				r, err := http.ReadRequest(bufio.NewReader(server))
				if err != nil {
					return
				}
				_ = r.Body.Close()
				if fail.Load() {
					_, _ = fmt.Fprint(server, "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 0\r\n\r\n")
					return
				}
				body := fmt.Sprintf(`{"protocol":%d,"node_id":"n2"}`, nodeproto.Protocol)
				_, _ = fmt.Fprintf(server, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
			}()
			return client, nil
		}

		sh, f, _, _ := clusterRouteFile(t)
		f.Server = "pg"
		f.Cluster.Alerts = &ClusterAlerts{Reminder: "0s", Webhook: &manifest.Webhook{URLSecret: "HOOK"}}
		deliveries := make(chan clusterDelivery, 16)
		initCluster := openCutoverCluster(t, Shared{}, f, deliveries)
		initCluster.Close()
		cutoverCredential(t, f.Cluster, "HOOK", "http://webhook.example.test/alerts")

		hs, err := engine.HostsOf("pg", map[string]engine.Host{"pg": opsHost{nodeDaemon: nodeDaemon{node: "n1"}}})
		if err != nil {
			t.Fatal(err)
		}
		hs.RegisterForTest(engine.Remote{
			NodeID:  "n2",
			Address: netip.MustParseAddrPort("127.0.0.1:7711"),
			Token:   []byte("node-token"),
		}, dialNode)
		nodes := []engine.Node{
			{ID: "n1", Hostname: "pg", Role: "manager", ManagerReachability: "reachable"},
			{ID: "n2", Hostname: "api1", Role: "worker"},
		}
		sh.Engine = engine.Assemble(&serverCluster{nodes: nodes}, hs)
		sh.Collector = metrics.New(fixedHost{metrics.Host{Mounts: []metrics.Mount{{Path: "/", Total: 10 << 30, Available: 8 << 30}}}}, nilDocker{})
		cutoverSample(t, sh.Collector)
		c := openCutoverCluster(t, sh, f, deliveries)
		defer c.Close()
		c.Start(context.Background())

		waitAlert := func(needle string) string {
			t.Helper()
			deadline := time.Now().Add(2 * time.Minute)
			for time.Now().Before(deadline) {
				select {
				case d := <-deliveries:
					if strings.Contains(d.text, needle) {
						return d.text
					}
				case <-time.After(5 * time.Second):
				}
			}
			t.Fatalf("did not receive alert matching %q", needle)
			return ""
		}

		down := waitAlert("server:api1: server api1 is unreachable")
		if !strings.Contains(down, "server api1") {
			t.Errorf("down alert = %q, want subject 'server api1'", down)
		}
		fail.Store(false)
		recovered := waitAlert("server:api1 recovered")
		if !strings.Contains(recovered, "server api1") {
			t.Errorf("recovered alert = %q, want subject 'server api1'", recovered)
		}
	})
}
