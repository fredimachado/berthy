package deploy

import (
	"context"
	"errors"
	"kedgr/internal/engine"
)

// Host is the part of one server's Docker daemon every deploy needs. The other host capabilities are asserted on the Host
// a deploy looks up, never on the cluster.
type Host interface {
	ResolveImage(context.Context, string, *engine.RegistryAuth) (string, error)
	PullImage(context.Context, string, *engine.RegistryAuth) error
	InspectImage(context.Context, string) (engine.Image, error)
	InspectContainerHealth(context.Context, string) (string, error)
}

// Hosts is the Docker host of each server of the cluster, by server name.
type Hosts interface {
	Host(server string) (Host, error)
	Servers() []string
	AgentServer() string
	ServerOf(ctx context.Context, nodeID string) (string, error)
}

var _ Host = engine.Host(nil)

// errHostsUnavailable is the answer for host work on a controller without hosts.
var errHostsUnavailable = errors.New("Docker unavailable") //nolint:staticcheck // Docker is a proper name and the public wording is shared.

// EngineHosts adapts the engine's lookup to the one a controller reads.
func EngineHosts(hs *engine.Hosts) Hosts { return engineHosts{hs} }

type engineHosts struct{ *engine.Hosts }

func (hs engineHosts) Host(server string) (Host, error) {
	h, err := hs.Hosts.Host(server)
	if err != nil {
		return nil, err
	}
	return h, nil
}

// OneServer is a cluster of one server, named server, whose Docker host is h.
func OneServer(server string, h Host) Hosts { return oneServer{name: server, host: h} }

type oneServer struct {
	name string
	host Host
}

func (o oneServer) Host(server string) (Host, error) {
	if server != o.name {
		return nil, &engine.UnknownServerError{Server: server}
	}
	return o.host, nil
}
func (o oneServer) Servers() []string                                { return []string{o.name} }
func (o oneServer) AgentServer() string                              { return o.name }
func (o oneServer) ServerOf(context.Context, string) (string, error) { return o.name, nil }

// hasDocker reports whether the controller has Docker: its cluster together with the hosts of the cluster's servers. A
// controller with one and not the other refuses as Docker unavailable at the same entries as one with neither, so missing
// hosts never read as a cluster without tasks or containers.
func (c *Controller) hasDocker() bool { return c.Engine != nil && c.Hosts != nil }

// agentHost is the host of the server the agent runs on: pulls, prunes, Compose, one-off containers and volumes run there
// until placement chooses a server.
func (c *Controller) agentHost() (Host, error) {
	if c.Hosts == nil {
		return nil, errHostsUnavailable
	}
	return c.Hosts.Host(c.Hosts.AgentServer())
}

// agentHostOr is the agent's host, or nil when there is none, for a capability check that treats both alike.
func (c *Controller) agentHostOr() Host {
	h, err := c.agentHost()
	if err != nil {
		return nil
	}
	return h
}

// taskHost is the host of the server that runs the Swarm task.
func (c *Controller) taskHost(ctx context.Context, t engine.ServiceTask) (Host, error) {
	return hostOfTask(ctx, c.Hosts, t)
}

func hostOfTask(ctx context.Context, hs Hosts, t engine.ServiceTask) (Host, error) {
	if hs == nil {
		return nil, errHostsUnavailable
	}
	server, err := hs.ServerOf(ctx, t.NodeID)
	if err != nil {
		return nil, err
	}
	return hs.Host(server)
}

// taskHealth is the health of the task's container, as the host that runs it reports it.
func (c *Controller) taskHealth(ctx context.Context, t engine.ServiceTask) (string, error) {
	return c.rollout().TaskHealth(ctx, t)
}

// rollout is what a rollout wait reads: the cluster's services and tasks, and each task's health on its own server.
func (c *Controller) rollout() rolloutView { return rolloutView{Engine: c.Engine, hosts: c.Hosts} }

type rolloutView struct {
	Engine
	hosts Hosts
}

func (v rolloutView) TaskHealth(ctx context.Context, t engine.ServiceTask) (string, error) {
	h, err := hostOfTask(ctx, v.hosts, t)
	if err != nil {
		return "", err
	}
	return h.InspectContainerHealth(ctx, t.ContainerID)
}

// Watch and EventsLive forward to the cluster when it offers events. Otherwise Watch answers (nil, func(){}) and EventsLive
// false, which paces exactly like a source without events.
func (v rolloutView) Watch(match func(engine.Event) bool) (<-chan engine.Event, func()) {
	if src, ok := v.Engine.(eventSource); ok {
		return src.Watch(match)
	}
	return nil, func() {}
}

func (v rolloutView) EventsLive() bool {
	src, ok := v.Engine.(eventSource)
	return ok && src.EventsLive()
}
