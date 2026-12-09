package engine

import (
	"context"
	"errors"
	"kedgr/internal/api"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestHostsLookup(t *testing.T) {
	a, b := &daemon{}, &daemon{}
	if _, err := HostsOf("a", map[string]Host{"b": b}); err == nil {
		t.Fatal("HostsOf accepted an agent server that has no host")
	}
	if _, err := HostsOf("a", map[string]Host{"a": a, "": b}); err == nil {
		t.Fatal("HostsOf accepted an empty server name")
	}
	if _, err := HostsOf("", map[string]Host{"": a}); err == nil {
		t.Fatal("HostsOf accepted an empty agent server name")
	}
	hs, err := HostsOf("a", map[string]Host{"b": b, "a": a})
	if err != nil {
		t.Fatal(err)
	}
	if hs.AgentServer() != "a" {
		t.Fatalf("agent server %q, want a", hs.AgentServer())
	}
	if h, err := hs.Host(t.Context(), "b"); err != nil || h != Host(b) {
		t.Fatalf("Host(b) = %v, %v; want b's host", h, err)
	}
	if h, err := hs.Host(t.Context(), "a"); err != nil || h != Host(a) {
		t.Fatalf("Host(a) = %v, %v; want a's host", h, err)
	}
	h, err := hs.Host(t.Context(), "x")
	var unknown *UnknownServerError
	if h != nil || !errors.As(err, &unknown) || unknown.Server != "x" || err.Error() != "unknown server x" {
		t.Fatalf("Host(x) = %v, %v; want *UnknownServerError for x", h, err)
	}
	servers, err := hs.Servers(t.Context())
	if err != nil || !slices.Equal(servers, []string{"a", "b"}) {
		t.Fatalf("servers %v, %v, want [a b]", servers, err)
	}
	servers[0] = "z"
	if again, err := hs.Servers(t.Context()); err != nil || !slices.Equal(again, []string{"a", "b"}) {
		t.Fatalf("servers after the caller changed its copy: %v, %v", again, err)
	}
}

func methodNames(t reflect.Type) map[string]bool {
	names := map[string]bool{}
	for i := 0; i < t.NumMethod(); i++ {
		names[t.Method(i).Name] = true
	}
	return names
}

var (
	clusterType = reflect.TypeOf((*Cluster)(nil)).Elem()
	hostType    = reflect.TypeOf((*Host)(nil)).Elem()
)

func TestScopesAreDisjoint(t *testing.T) {
	host := methodNames(hostType)
	for name := range methodNames(clusterType) {
		if host[name] {
			t.Errorf("%s is both a Cluster and a Host method", name)
		}
	}
}

func TestNewEngineIsTheHostOfItsAgentServer(t *testing.T) {
	e := New(filepath.Join(t.TempDir(), "none.sock"), "box", nil)
	hs := e.Hosts()
	if hs == nil {
		t.Fatal("New(socket, server).Hosts() is nil")
	}
	if got := hs.localServers(); !slices.Equal(got, []string{"box"}) || hs.AgentServer() != "box" {
		t.Fatalf("own servers %v, agent server %q; want [box], box", got, hs.AgentServer())
	}
	h, err := hs.Host(t.Context(), hs.AgentServer())
	if d, ok := h.(*daemon); err != nil || !ok || d.client != e.Cluster().(*manager).client {
		t.Fatalf("the agent server's host is %v, %v; want the daemon of the engine's connection", h, err)
	}
	if again := e.Hosts(); again != hs {
		t.Fatal("Hosts built a second lookup")
	}
}

func TestAppsReadsTheEnginesHosts(t *testing.T) {
	e := fakeEngine(func(*http.Request) (*http.Response, error) { return response(200, `[]`), nil })
	hs := e.Hosts()
	if hs == nil {
		t.Fatal("an Engine built without New has no Hosts")
	}
	h, err := hs.Host(t.Context(), hs.AgentServer())
	if d, ok := h.(*daemon); err != nil || !ok || d.client != e.client {
		t.Fatalf("the agent server's host is %v, %v; want the daemon of the engine's connection", h, err)
	}
	// The cached lookup's host is swapped for one with an inventory of its own. Only an Apps that reads this lookup sees it.
	hs.byName[hs.AgentServer()] = markedHost{Host: e.daemon}
	apps, err := e.Apps(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 1 || apps[0].Ref != (api.AppRef{Kind: "compose", Name: "marked"}) {
		t.Fatalf("apps %+v; want only the marked host's Compose app", apps)
	}
	if e.Hosts() != hs {
		t.Fatal("Apps built its own lookup")
	}
}

// markedHost is a host whose inventory holds one Compose app, marked, that no other host has.
type markedHost struct{ Host }

func (markedHost) ReplicaInventory(context.Context) (HostReplicas, error) {
	return HostReplicas{Compose: []api.App{{Ref: api.AppRef{Kind: "compose", Name: "marked"}, Roles: []api.Role{{Name: "web", Replicas: []api.Replica{{ContainerID: "marked-1"}}}}}}}, nil
}

func (markedHost) FillReplicaDetails(context.Context, []*api.Replica) error { return nil }
