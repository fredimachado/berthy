package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"kedgr/internal/api"
	"kedgr/internal/logs"
	"kedgr/internal/metrics"
	"sort"
	"sync"
	"time"
)

// Cluster is the Swarm manager API of the agent's cluster: services, tasks, networks and the manager's event feed. One per
// agent. It never reads a container, an image, a volume or a daemon's own state; those belong to a Host.
type Cluster interface {
	InspectService(ctx context.Context, id string) (ServiceSnapshot, error)
	CreateService(ctx context.Context, spec json.RawMessage, auth *RegistryAuth) (string, error)
	UpdateService(ctx context.Context, id string, version uint64, spec json.RawMessage, auth *RegistryAuth) error
	DeleteService(ctx context.Context, id string) error
	ServiceTasks(ctx context.Context, serviceID string) ([]ServiceTask, error)
	InventoryServices(ctx context.Context) ([]InventoryService, error)
	InspectNetwork(ctx context.Context, name string) (Network, error)
	Nodes(ctx context.Context) ([]Node, error)
	// SwarmApps is the Swarm part of Apps: each service with its active tasks, as replicas without container details, and
	// the node ID of each listed task, empty while Swarm has not placed it.
	SwarmApps(ctx context.Context) (apps []api.App, taskNodes map[string]string, err error)
	Watch(match func(Event) bool) (<-chan Event, func())
	EventsLive() bool
}

// Host is one server's Docker daemon: its containers, images, volumes, logs, execs, stats and its own state.
type Host interface {
	Info(ctx context.Context) (DaemonInfo, error)
	Version(ctx context.Context) (DaemonVersion, error)
	DiskUsage(ctx context.Context) (api.DockerDisk, error)
	NodeID(ctx context.Context) (string, error)
	LoggingDriver(ctx context.Context) (string, error)
	PublishedPorts(ctx context.Context) ([]PublishedPort, error)
	Events(ctx context.Context, since time.Time, f EventFilter) (EventStream, error)
	ReplicaInventory(ctx context.Context) (HostReplicas, error)
	FillReplicaDetails(ctx context.Context, replicas []*api.Replica) error
	Containers(ctx context.Context) ([]metrics.ContainerRef, error)
	Stats(ctx context.Context, id string) (metrics.RawContainer, error)
	InventoryContainers(ctx context.Context) ([]InventoryContainer, error)
	ComposeContainers(ctx context.Context, project string) ([]ComposeContainer, error)
	ComposeContainerImages(ctx context.Context, containers []ComposeContainer) ([]ComposeContainer, error)
	InspectContainer(ctx context.Context, id string) (ContainerSnapshot, error)
	InspectContainerHealth(ctx context.Context, id string) (string, error)
	InspectContainerDetail(ctx context.Context, id string) (ContainerDetail, error)
	DiagnoseContainer(ctx context.Context, id string) (ContainerDiagnosis, error)
	ContainerEnv(ctx context.Context, id string) ([]string, error)
	LastContainerExitCode(ctx context.Context, id string, since, until time.Time) (int, bool, error)
	CreateContainer(ctx context.Context, name string, spec json.RawMessage) (string, error)
	StartContainer(ctx context.Context, id string) error
	StopContainer(ctx context.Context, id string, seconds int) error
	WaitContainer(ctx context.Context, id string) (int, error)
	RemoveContainer(ctx context.Context, id string) error
	Open(ctx context.Context, id string, opts logs.OpenOptions) (io.ReadCloser, bool, error)
	LogTail(ctx context.Context, id string, lines, maxBytes int) (string, bool, error)
	ContainerLogs(ctx context.Context, id string) ([]byte, error)
	Exec(ctx context.Context, id string, command []string) (ExecResult, error)
	ExecDiscard(ctx context.Context, id string, command []string) (int, error)
	ExecStream(ctx context.Context, id string, command []string, stdin io.Reader, stdout io.Writer, tailMax int) (exit int, tail string, execID string, err error)
	ExecExitCode(ctx context.Context, execID string) (int, error)
	ExecRunning(ctx context.Context, execID string) (bool, error)
	Attach(ctx context.Context, id string, stdin bool) (io.ReadCloser, io.WriteCloser, *BoundedBuffer, error)
	AttachStream(ctx context.Context, id string, stdin io.Reader, stdout io.Writer, tailMax int, start func() error) (tail string, inErr, err error)
	StartExecSession(ctx context.Context, containerID string, command []string, tty bool) (*Stream, string, error)
	AttachSession(ctx context.Context, containerID string) (*Stream, error)
	ResizeExec(ctx context.Context, execID string, rows, cols uint16) error
	ResizeContainer(ctx context.Context, containerID string, rows, cols uint16) error
	ResolveImage(ctx context.Context, ref string, auth *RegistryAuth) (string, error)
	PullImage(ctx context.Context, ref string, auth *RegistryAuth) error
	InspectImage(ctx context.Context, ref string) (Image, error)
	InspectImageContent(ctx context.Context, ref string) (ImageContent, error)
	InventoryImages(ctx context.Context) ([]InventoryImage, error)
	RemoveImageRef(ctx context.Context, ref string) error
	RemoveUnusedImage(ctx context.Context, ref string) error
	ImportImage(ctx context.Context, repo, tag string, changes []string, archive []byte) error
	CreateVolume(ctx context.Context, name string, labels map[string]string) error
	RemoveVolume(ctx context.Context, name string) error
	InspectVolume(ctx context.Context, name string) (VolumeInfo, error)
	VolumeExists(ctx context.Context, name string) (bool, error)
	VolumeLabels(ctx context.Context, name string) (map[string]string, bool, error)
	ProjectVolumes(ctx context.Context, project string) ([]string, error)
	ProjectNetworks(ctx context.Context, project string) ([]string, error)
}

// DaemonInfo is what a daemon's /info says about itself.
type DaemonInfo struct {
	Name, DockerRootDir, LoggingDriver string
	MemoryLimit                        *bool
	Swarm                              SwarmInfo
}

// SwarmInfo is the daemon's own view of its Swarm membership.
type SwarmInfo struct {
	NodeID, LocalNodeState string
	ControlAvailable       bool
}

// DaemonVersion is the API version range a daemon serves.
type DaemonVersion struct{ APIVersion, MinAPIVersion string }

// HostReplicas is what one daemon knows of the replicas Apps lists: its Compose apps (Health "unknown", ExitCode of an exited
// container), and the container of each Swarm task it runs, from com.docker.swarm.task.id.
type HostReplicas struct {
	Compose        []api.App
	TaskContainers map[string]string
}

// Hosts is the Docker host of each server of the agent's cluster, by server name, and the name of the server of each Swarm
// node. Its servers never change after it is built.
type Hosts struct {
	agent  string
	byName map[string]Host
	// remotes is the Host of each registered server, by Swarm node ID, reached through its kedgr node.
	remotes map[string]*daemon
	// nodes lists the cluster's nodes, which ServerOf names. Assemble sets it; without it only the agent's node has a server.
	nodes func(context.Context) ([]Node, error)
	// agentNode caches the Swarm node ID of the agent's server, as its host reports it, once it has been read.
	mu        sync.Mutex
	agentNode string
}

// UnknownNodeError is the answer for a Swarm node ID that the cluster does not list, or for no node ID at all. A caller treats
// it like an unreachable host: the task on that node has no server.
type UnknownNodeError struct{ NodeID string }

func (e *UnknownNodeError) Error() string { return "unknown node " + e.NodeID }

// UnknownServerError is the answer for a server name that has no Host.
type UnknownServerError struct{ Server string }

func (e *UnknownServerError) Error() string { return "unknown server " + e.Server }

// HostsOf builds the lookup. The agent's server must be one of the names, and no name may be empty.
func HostsOf(agent string, byName map[string]Host) (*Hosts, error) {
	if _, ok := byName[agent]; !ok || agent == "" {
		return nil, fmt.Errorf("agent server %q has no host", agent)
	}
	copied := make(map[string]Host, len(byName))
	for name, h := range byName {
		if name == "" || h == nil {
			return nil, errors.New("every server needs a name and a host")
		}
		copied[name] = h
	}
	return &Hosts{agent: agent, byName: copied}, nil
}

// Host returns the Host of the named server, or an *UnknownServerError.
func (hs *Hosts) Host(server string) (Host, error) {
	if h, ok := hs.byName[server]; ok {
		return h, nil
	}
	return nil, &UnknownServerError{Server: server}
}

// Servers returns the server names, sorted. The caller owns the slice.
func (hs *Hosts) Servers() []string {
	names := make([]string, 0, len(hs.byName))
	for name := range hs.byName {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// AgentServer names the server the agent runs on.
func (hs *Hosts) AgentServer() string { return hs.agent }

// ServerOf names the server of the Swarm node with this ID: AgentServer for the agent's own node, without listing the nodes,
// and the name ServerNames gives any other listed node. An ID the cluster does not list, or no ID, is an *UnknownNodeError,
// never the agent's server.
func (hs *Hosts) ServerOf(ctx context.Context, nodeID string) (string, error) {
	return hs.serverNamer(ctx)(nodeID)
}

// serverNamer is ServerOf for one caller that names many nodes: it lists the nodes at most once, and only for a node that
// is not the agent's.
func (hs *Hosts) serverNamer(ctx context.Context) func(nodeID string) (string, error) {
	var names map[string]string
	return func(nodeID string) (string, error) {
		if nodeID == "" {
			return "", &UnknownNodeError{}
		}
		agentNode, err := hs.agentNodeID(ctx)
		if err != nil {
			return "", err
		}
		if nodeID == agentNode {
			return hs.agent, nil
		}
		if names == nil && hs.nodes != nil {
			nodes, err := hs.nodes(ctx)
			if err != nil {
				return "", err
			}
			names = ServerNames(agentNode, hs.agent, nodes)
		}
		if name, ok := names[nodeID]; ok {
			return name, nil
		}
		return "", &UnknownNodeError{NodeID: nodeID}
	}
}

// agentNodeID is the Swarm node ID of the agent's server. It is read from the agent's host the first time it is needed and
// kept; a failed read is not kept.
func (hs *Hosts) agentNodeID(ctx context.Context) (string, error) {
	hs.mu.Lock()
	id := hs.agentNode
	hs.mu.Unlock()
	if id != "" {
		return id, nil
	}
	id, err := hs.byName[hs.agent].NodeID(ctx)
	if err != nil {
		return "", err
	}
	hs.mu.Lock()
	hs.agentNode = id
	hs.mu.Unlock()
	return id, nil
}
