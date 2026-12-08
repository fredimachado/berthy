package engine

import (
	"context"
	"net"
)

// RegisterForTest registers the server r on hs, reached through dial rather than over TCP, for a test in another package
// that needs a registered server whose node it controls, such as one that never answers. It is called before Assemble and
// before hs is used. Production code registers servers through New.
func (hs *Hosts) RegisterForTest(r Remote, dial func(context.Context) (net.Conn, error)) {
	if hs.remotes == nil {
		hs.remotes = map[string]*daemon{}
	}
	hs.remotes[r.NodeID] = newRemoteHost(r, dial)
}
