package deploy

import (
	"context"
	"slices"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/state"
)

// diagServer is a serverHost that also answers the diagnostic reads: every container it is asked about exited 1 and
// printed one line naming the server.
type diagServer struct{ *serverHost }

func (h diagServer) DiagnoseContainer(_ context.Context, id string) (engine.ContainerDiagnosis, error) {
	h.log("diagnose %s", id)
	return engine.ContainerDiagnosis{State: "exited", ExitCode: 1}, nil
}
func (h diagServer) LogTail(_ context.Context, id string, _, _ int) (string, bool, error) {
	h.log("tail %s", id)
	return "boom on " + h.name + "\n", false, nil
}

// diagServers is a cluster of the agent's server a, server b on node n2, and server c on node n3, whose node does not
// answer.
type diagServers struct{ a, b diagServer }

func (s diagServers) Host(_ context.Context, name string) (Host, error) {
	switch name {
	case "a":
		return s.a, nil
	case "b":
		return s.b, nil
	case "c":
		return nil, &engine.ServerError{Server: "c", Fault: engine.ServerUnreachable}
	}
	return nil, &engine.UnknownServerError{Server: name}
}
func (diagServers) Servers(context.Context) ([]string, error) { return []string{"a", "b", "c"}, nil }
func (diagServers) AgentServer() string                       { return "a" }
func (diagServers) ServerOf(_ context.Context, node string) (string, error) {
	switch node {
	case "n2":
		return "b", nil
	case "n3":
		return "c", nil
	}
	return "a", nil
}

// taskCluster is a cluster whose service lists tasks.
type taskCluster struct {
	Engine
	tasks []engine.ServiceTask
}

func (c taskCluster) ServiceTasks(context.Context, string) ([]engine.ServiceTask, error) {
	return c.tasks, nil
}

// A failed task's evidence is read on the server that runs it: the task on b is inspected and its logs read there, the
// agent's server a gets no call, and the diagnostic names b. A task whose server cannot be reached gets that server's
// public note and no evidence.
func TestDiagnosticsReadEachTaskOnItsServer(t *testing.T) {
	gen := map[string]string{"kedgr.operation": "op1"}
	hosts := diagServers{a: diagServer{&serverHost{name: "a"}}, b: diagServer{&serverHost{name: "b"}}}
	c := &Controller{Store: openStore(t), Environment: "stage", Hosts: hosts, Engine: taskCluster{tasks: []engine.ServiceTask{
		{ID: "t-b", ServiceID: "id", NodeID: "n2", ContainerID: "c-b", State: "failed", Labels: gen},
		{ID: "t-c", ServiceID: "id", NodeID: "n3", ContainerID: "c-c", State: "failed", Labels: gen},
	}}}
	out, _ := c.captureRollout(context.Background(), "op1", []roleWork{{intent: state.Intent{Role: "web", Name: "app-web", ServiceID: "id"}}})
	byTask := map[string]rolloutDiagnostic{}
	for _, d := range out {
		byTask[d.TaskID] = d
	}
	b, ok := byTask["t-b"]
	if !ok || b.Server != "b" || b.Logs != "boom on b\n" || b.ExitCode == nil || *b.ExitCode != 1 {
		t.Errorf("the task on b: %+v", b)
	}
	if got := hosts.b.callList(); got != "diagnose c-b;tail c-b" {
		t.Errorf("server b calls %q, want the inspect and the log tail", got)
	}
	if got := hosts.a.callList(); got != "" {
		t.Errorf("the agent's server a was asked: %q", got)
	}
	unreachable, ok := byTask["t-c"]
	if !ok || unreachable.Server != "c" || unreachable.Logs != "" || !slices.Contains(unreachable.notes, "server c is unreachable") {
		t.Errorf("the task on unreachable c: %+v, notes %q", unreachable, unreachable.notes)
	}
}

// A task Swarm rejected on a node before it made a container still names that node's server. With no container there
// is nothing to inspect or tail, so the server gets no read.
func TestDiagnosticsNameTheServerOfATaskWithoutAContainer(t *testing.T) {
	gen := map[string]string{"kedgr.operation": "op1"}
	hosts := diagServers{a: diagServer{&serverHost{name: "a"}}, b: diagServer{&serverHost{name: "b"}}}
	c := &Controller{Store: openStore(t), Environment: "stage", Hosts: hosts, Engine: taskCluster{tasks: []engine.ServiceTask{
		{ID: "t-b", ServiceID: "id", NodeID: "n2", State: "rejected", Message: "no suitable node", Labels: gen},
	}}}
	out, _ := c.captureRollout(context.Background(), "op1", []roleWork{{intent: state.Intent{Role: "web", Name: "app-web", ServiceID: "id"}}})
	if len(out) != 1 || out[0].TaskID != "t-b" || out[0].Server != "b" || out[0].Error != "no suitable node" || len(out[0].notes) != 0 {
		t.Fatalf("diagnostics %+v, want the rejected task on b with its Swarm message and no capture note", out)
	}
	if got := hosts.b.callList() + hosts.a.callList(); got != "" {
		t.Errorf("a server was asked: %q", got)
	}
}
