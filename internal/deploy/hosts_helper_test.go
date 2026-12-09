package deploy

import (
	"context"
	"reflect"

	"kedgr/internal/engine"
)

// hostOf is the one-server cluster whose host is the test's engine fake. A nil engine, untyped or typed, has no hosts.
func hostOf(e any) Hosts {
	if e == nil || reflect.ValueOf(e).Kind() == reflect.Pointer && reflect.ValueOf(e).IsNil() {
		return nil
	}
	return OneServer("test", e.(Host))
}

// soleNode is e for a test of a move, which needs the cluster's node list (soleHost): e, listing one node, the agent's
// own. It keeps e's service inventory, if e has one, so nothing but the node list changes.
func soleNode(e Engine) Engine {
	if si, ok := e.(serviceInventory); ok {
		return soleNodeInventory{soleNodeEngine{e}, si}
	}
	return soleNodeEngine{e}
}

type soleNodeEngine struct{ Engine }

func (soleNodeEngine) Nodes(context.Context) ([]engine.Node, error) {
	return []engine.Node{{ID: fallbackNodeID, State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "test"}}}, nil
}

type soleNodeInventory struct {
	soleNodeEngine
	serviceInventory
}

// engineAndHost is a fake that embeds both scopes, so it can stand for a cluster and the host of its one server.
type engineAndHost interface {
	Engine
	Host
}
