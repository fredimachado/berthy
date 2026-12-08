package engine

import (
	"context"
	"net/http"
)

// testDocker is one Docker client seen through both of its scopes, the cluster's manager and the agent server's daemon, with
// the Engine that holds them. A test of one Docker request reads it as either.
type testDocker struct {
	*client
	*manager
	*daemon
	*Engine
}

// testEngine is the testDocker of an HTTP client.
func testEngine(h *http.Client) *testDocker {
	return testDockerOf(engineOf(&client{http: h}, ""))
}

// newTestEngine is the testDocker of a dialer, as New builds one.
func newTestEngine(dial dialFunc) *testDocker {
	return testDockerOf(engineOf(dialClient(dial), ""))
}

// testDockerOf reads the Engine's manager and its agent server's daemon.
func testDockerOf(e *Engine) *testDocker {
	hs := e.Hosts()
	h, err := hs.Host(context.Background(), hs.AgentServer())
	if err != nil {
		panic(err)
	}
	m := e.cluster.(*manager)
	return &testDocker{client: m.client, manager: m, daemon: h.(*daemon), Engine: e}
}
