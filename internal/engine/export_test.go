package engine

import (
	"context"
	"net"
)

// NewRemoteHostForTest is newRemoteHost for the tests in engine_test: the Host of the registered server r, reached
// through dial, or over TCP to r.Address when dial is nil. TestEngineHandsOutHostsOnlyByName does not load test files, so
// this hand-out stays out of the engine's API.
func NewRemoteHostForTest(r Remote, dial func(context.Context) (net.Conn, error)) Host {
	return newRemoteHost(r, dial)
}
