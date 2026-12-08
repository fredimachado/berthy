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
