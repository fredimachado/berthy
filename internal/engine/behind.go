package engine

import "context"

// behindNode is the Host of a server whose node's hello named nodeproto.Protocol-1, which the agent still accepts so a
// node can be upgraded after the agent. It answers everything that protocol serves through the node. Compose and
// LocalNetwork came with protocol 2, so they refuse with ServerBehind and send nothing: a node that cannot run Compose
// changes nothing on its server. ComposeRefusal gives the same refusal to a caller that checks before it starts. When the
// protocol moves past 2, TestRemoteHostOneProtocolBehind fails until this lists what the protocol before it lacks.
type behindNode struct {
	*daemon
	server string
}

// ComposeRefusal is the ServerBehind error of the server.
func (b behindNode) ComposeRefusal() error {
	return &ServerError{Server: b.server, Fault: ServerBehind}
}

func (b behindNode) RunCompose(context.Context, ComposeRun) ([]byte, []byte, error) {
	return nil, nil, b.ComposeRefusal()
}

func (b behindNode) LocalNetwork(context.Context, string) (Network, error) {
	return Network{}, b.ComposeRefusal()
}
