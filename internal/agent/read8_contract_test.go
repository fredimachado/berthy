package agent

import (
	"berthy/internal/api"
	"testing"
)

func TestRemainingSharedContracts(t *testing.T) {
	_ = api.AgentInfo{}
	_ = api.DiskUsage{}
	_ = api.DockerDisk{}
	_ = api.CheckState{}
	_ = api.ClusterCheckState{}
	_ = api.AlertTestResult{}
	_ = api.AlertChannel{}
	_ = api.ImageTagsRequest{}
	_ = api.IngressStatus{}
	_ = api.TunnelStatus{}
	_ = api.RoleStatus{}
	_ = api.RouteStatus{}
	_ = api.LogDone{}
}
