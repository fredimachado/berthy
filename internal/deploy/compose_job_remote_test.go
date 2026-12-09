package deploy

import (
	"context"
	"io"
	"slices"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/jobs"
	"kedgr/internal/manifest"
)

// ExecStream runs a job's command in a container of the server, and records it as "SERVER ExecStream CONTAINER".
func (h execHost) ExecStream(_ context.Context, id string, _ []string, _ io.Reader, _ io.Writer, _ int) (int, string, string, error) {
	if err := h.read("ExecStream " + id); err != nil {
		return 0, "", "", err
	}
	return 0, "", "exec-" + id, nil
}

// A scheduled job of a Compose app placed on b runs as an exec in b's container, found on b's Docker, never in the agent's.
// When b cannot be reached, at its lookup, when its container list gets no answer or when the exec does, the run records
// b's text, never the agent's "no running container" (4d).
func TestComposeJobRunsOnTheAppsServer(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	c, calls, m := remoteComposeController(t, runner)
	hs := c.Hosts.(networkHosts)
	docker := map[string]*composeDocker{}
	for _, server := range []string{"a", "b"} {
		h := hs.by[server].(networkHost)
		docker[server] = newComposeDocker()
		h.composeDocker = docker[server]
		hs.by[server] = execHost{readsHost{h, calls}}
	}
	// The agent's server runs a container of the same project and service: a job that looked there would run in it.
	docker["a"].containers = []engine.ComposeContainer{{ID: "a-db-1", Service: "database", State: "running"}}
	docker["b"].containers = []engine.ComposeContainer{{ID: "b-db-1", Service: "database", State: "running"}}
	job := manifest.Job{App: "db", Command: []string{"pg_dump"}, Timeout: "1m"}
	run := func() jobs.Outcome {
		t.Helper()
		out, err := c.RunCommand(context.Background(), m, "job", "dump", "1", job, jobs.Streams{})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		return out
	}
	if out := run(); out.Container != "b-db-1" || out.Exit == nil || *out.Exit != 0 {
		t.Fatalf("job outcome %+v, want an exec in b's container", out)
	}
	calls.mu.Lock()
	reads := append([]string(nil), calls.reads...)
	calls.mu.Unlock()
	if want := []string{"b ComposeContainers", "b ExecStream b-db-1"}; !slices.Equal(reads, want) {
		t.Fatalf("Docker calls %q, want %q", reads, want)
	}
	const want = "server b is unreachable"
	for _, fault := range []string{"b ComposeContainers", "b ExecStream b-db-1"} {
		calls.mu.Lock()
		calls.failing = map[string]bool{fault: true}
		calls.mu.Unlock()
		if out := run(); out.Detail != want || out.Exit != nil {
			t.Errorf("job with %s unanswered: outcome %+v, want %q", fault, out, want)
		}
	}
	calls.mu.Lock()
	calls.failing = nil
	calls.mu.Unlock()
	hs.fault["b"] = &engine.ServerError{Server: "b", Fault: engine.ServerUnreachable}
	if out := run(); out.Detail != want || out.Exit != nil {
		t.Errorf("job with b unreachable: outcome %+v, want %q", out, want)
	}
}
