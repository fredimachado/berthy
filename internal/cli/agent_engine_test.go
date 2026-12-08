package cli

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"kedgr/internal/agent"
	"kedgr/internal/engine"
)

// The agent's engine is built from the registered servers it read, and the node tokens read are cleared before the
// engine is handed back: each remote host keeps its own copy. A failed read builds nothing.
func TestAgentEngineClearsTheTokensItRead(t *testing.T) {
	token := []byte("node token")
	read := func(context.Context, agent.ClusterConfig) ([]engine.Remote, error) {
		return []engine.Remote{{NodeID: "n2", Token: token}}, nil
	}
	e, err := agentEngine(t.Context(), agent.File{}, "box", read)
	if err != nil || e == nil {
		t.Fatalf("agentEngine = %v, %v", e, err)
	}
	if !bytes.Equal(token, make([]byte, len(token))) {
		t.Errorf("token %q after the engine was built, want it cleared", token)
	}
	failed := errors.New("unreadable")
	if e, err := agentEngine(t.Context(), agent.File{}, "box", func(context.Context, agent.ClusterConfig) ([]engine.Remote, error) {
		return nil, failed
	}); e != nil || !errors.Is(err, failed) {
		t.Errorf("agentEngine after a failed read = %v, %v", e, err)
	}
}
