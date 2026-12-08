package agent

import (
	"context"
	"errors"

	"kedgr/internal/engine"
)

// agentHost is the host of the server the agent runs on. A nil engine is Docker absent, not a panic.
func agentHost(e *engine.Engine) (engine.Host, error) {
	if e == nil {
		return nil, errors.New("Docker unavailable") //nolint:staticcheck // Docker is a proper name and the public wording is shared.
	}
	hs := e.Hosts()
	// The agent's own server is its daemon: Host makes no call for it, so no context bounds the lookup.
	return hs.Host(context.Background(), hs.AgentServer())
}
