package engine

import "kedgr/internal/api"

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
