package agent

import (
	"context"
	"reflect"

	"kedgr/internal/deploy"
	"kedgr/internal/engine"
)

// hostOf is the one-server cluster whose host is the test's engine fake. A nil engine, untyped or typed, has no hosts.
func hostOf(e any) deploy.Hosts {
	if e == nil || reflect.ValueOf(e).Kind() == reflect.Pointer && reflect.ValueOf(e).IsNil() {
		return nil
	}
	return deploy.OneServer("test", e.(deploy.Host))
}

// deployEngineHost is a fake that embeds both scopes, so it can stand for a cluster and the host of its one server.
type deployEngineHost interface {
	deploy.Engine
	deploy.Host
}

// clusterAndHost is a real engine's cluster and its agent server's host as one value, for a fake that overrides a method of
// either.
type clusterAndHost struct {
	deploy.Engine
	deploy.Host
}

// bothOf is the cluster and the agent server's host of e.
func bothOf(e *engine.Engine) deployEngineHost {
	hs := e.Hosts()
	h, err := hs.Host(context.Background(), hs.AgentServer())
	if err != nil {
		panic(err)
	}
	return clusterAndHost{Engine: e.Cluster(), Host: h}
}
