package nodeproto

// Routes is the allowlist of Protocol: every request the engine.Host methods of *daemon send, and nothing else. Each entry
// names the methods that send it. A query lists every key any of them sets. Methods of the Swarm manager (services, tasks,
// nodes, Swarm networks) are not Host methods and have no route.
var Routes = []Route{
	// Version and InspectImageContent: the one request without a version segment.
	{"GET", "", []string{"version"}, nil, false, ScopeRead},
	// Info, NodeID, LoggingDriver.
	{"GET", "v1.44", []string{"info"}, nil, false, ScopeRead},
	// DiskUsage.
	{"GET", "v1.44", []string{"system", "df"}, nil, false, ScopeRead},
	// Events and LastContainerExitCode.
	{"GET", "v1.44", []string{"events"}, []string{"since", "until", "filters"}, false, ScopeRead},
	// PublishedPorts, Containers, ReplicaInventory, InventoryContainers, ComposeContainers.
	{"GET", "v1.44", []string{"containers", "json"}, []string{"all", "filters"}, false, ScopeRead},
	// ProjectNetworks.
	{"GET", "v1.44", []string{"networks"}, []string{"filters"}, false, ScopeRead},
	// ProjectVolumes.
	{"GET", "v1.44", []string{"volumes"}, []string{"filters"}, false, ScopeRead},
	// InventoryImages.
	{"GET", "v1.44", []string{"images", "json"}, []string{"all"}, false, ScopeRead},

	// FillReplicaDetails, InspectContainer, InspectContainerHealth, InspectContainerDetail, DiagnoseContainer, ContainerEnv,
	// and Open before it reads the logs.
	{"GET", "v1.44", []string{"containers", "{id}", "json"}, nil, false, ScopeContainer},
	// Stats.
	{"GET", "v1.44", []string{"containers", "{id}", "stats"}, []string{"stream", "one-shot"}, false, ScopeContainer},
	// ContainerLogs, and Open for LogTail and the log readers.
	{"GET", "v1.44", []string{"containers", "{id}", "logs"}, []string{"stdout", "stderr", "timestamps", "tail", "follow", "since"}, false, ScopeContainer},
	// StartContainer.
	{"POST", "v1.44", []string{"containers", "{id}", "start"}, nil, false, ScopeContainer},
	// StopContainer.
	{"POST", "v1.44", []string{"containers", "{id}", "stop"}, []string{"t"}, false, ScopeContainer},
	// WaitContainer.
	{"POST", "v1.44", []string{"containers", "{id}", "wait"}, []string{"condition"}, false, ScopeContainer},
	// RemoveContainer.
	{"DELETE", "v1.44", []string{"containers", "{id}"}, []string{"force"}, false, ScopeContainer},
	// Attach, AttachStream and AttachSession.
	{"POST", "v1.44", []string{"containers", "{id}", "attach"}, []string{"stream", "stdin", "stdout", "stderr"}, true, ScopeContainer},
	// ResizeContainer.
	{"POST", "v1.44", []string{"containers", "{id}", "resize"}, []string{"h", "w"}, false, ScopeContainer},
	// Exec, ExecDiscard, ExecStream and StartExecSession create the exec.
	{"POST", "v1.44", []string{"containers", "{id}", "exec"}, nil, false, ScopeContainer},

	// Exec, ExecDiscard and ExecStream without stdin start the exec without an upgrade; StartExecSession upgrades.
	{"POST", "v1.44", []string{"exec", "{id}", "start"}, nil, true, ScopeExec},
	// ExecExitCode and ExecRunning.
	{"GET", "v1.44", []string{"exec", "{id}", "json"}, nil, false, ScopeExec},
	// ResizeExec.
	{"POST", "v1.44", []string{"exec", "{id}", "resize"}, []string{"h", "w"}, false, ScopeExec},

	// LocalNetwork: read-only, and a network has no owner.
	{"GET", "v1.44", []string{"networks", "{id}"}, nil, false, ScopeNetwork},

	// VolumeExists (and so CreateVolume), VolumeLabels, InspectVolume.
	{"GET", "v1.44", []string{"volumes", "{id}"}, nil, false, ScopeVolume},
	// RemoveVolume.
	{"DELETE", "v1.44", []string{"volumes", "{id}"}, nil, false, ScopeVolume},

	// InspectImage, and InspectImageContent on a daemon older than API 1.48.
	{"GET", "v1.44", []string{"images", "{id}", "json"}, nil, false, ScopeImage},
	// InspectImageContent on API 1.48 or later, which reports manifests.
	{"GET", "v1.48", []string{"images", "{id}", "json"}, []string{"manifests"}, false, ScopeImage},
	// RemoveImageRef and RemoveUnusedImage.
	{"DELETE", "v1.44", []string{"images", "{id}"}, nil, false, ScopeImage},
	// ResolveImage.
	{"GET", "v1.44", []string{"distribution", "{id}", "json"}, nil, false, ScopeImage},

	// CreateContainer.
	{"POST", "v1.44", []string{"containers", "create"}, []string{"name"}, false, ScopeCreateContainer},
	// CreateVolume.
	{"POST", "v1.44", []string{"volumes", "create"}, nil, false, ScopeCreateVolume},
	// PullImage (fromImage) and ImportImage (fromSrc "-", repo, tag, and one changes key per instruction).
	{"POST", "v1.44", []string{"images", "create"}, []string{"fromImage", "fromSrc", "repo", "tag", "changes"}, false, ScopeImageImport},
}
