package engine

import (
	"context"
	"net"
	"net/netip"
)

// Remote is one registered server the agent reaches through kedgr node: its Swarm node ID, the private address its node
// listens on, and the node token.
type Remote struct {
	NodeID  string
	Address netip.AddrPort
	Token   []byte
}

// ServerFault is why a server's Host cannot be used. The set is closed.
type ServerFault int

const (
	ServerUnreachable  ServerFault = iota + 1 // no answer, or not a valid hello
	ServerRefused                             // the node refused the token (401)
	ServerMismatch                            // the hello names another Swarm node
	ServerUnsupported                         // protocol outside {nodeproto.Protocol-1, nodeproto.Protocol}
	ServerUnregistered                        // a Swarm node with no row in the servers table
)

// ServerError is a server whose Host cannot be used, and why. Its text is fixed but for Server, which comes from
// ServerNames, so deploy.PublicMessage shows it.
type ServerError struct {
	Server string
	Fault  ServerFault
}

func (e *ServerError) Error() string {
	switch e.Fault {
	case ServerRefused:
		return "server " + e.Server + " refused the agent's node token"
	case ServerMismatch:
		return "server " + e.Server + " answers as another node"
	case ServerUnsupported:
		return "server " + e.Server + " runs a node this agent does not support; upgrade it with kedgr setup"
	case ServerUnregistered:
		return "server " + e.Server + " has no kedgr node; set it up with kedgr setup"
	}
	return "server " + e.Server + " is unreachable"
}

// newRemoteHost is the Host of the registered server r, reached through its kedgr node. Its connections come from dial,
// or over TCP to r.Address when dial is nil.
func newRemoteHost(r Remote, dial dialFunc) *daemon {
	if dial == nil {
		address := r.Address.String()
		dial = func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", address)
		}
	}
	return &daemon{client: dialClient(dial)}
}
