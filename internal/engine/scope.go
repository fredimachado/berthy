package engine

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
