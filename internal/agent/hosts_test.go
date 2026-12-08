package agent

import (
	"path/filepath"
	"slices"
	"testing"

	"kedgr/internal/engine"
)

func TestAgentHostIsTheNamedAgentServer(t *testing.T) {
	e := engine.New(filepath.Join(t.TempDir(), "none.sock"), "box", nil)
	h, err := agentHost(e)
	if err != nil {
		t.Fatal(err)
	}
	if want, err := e.Hosts().Host("box"); err != nil || h != want {
		t.Fatalf("the agent host is %v; want the host of box, %v (%v)", h, want, err)
	}
	if got := e.Hosts().Servers(); !slices.Equal(got, []string{"box"}) {
		t.Fatalf("servers %v; want [box]", got)
	}
	h, err = agentHost(nil)
	if err == nil || err.Error() != "Docker unavailable" || h != nil {
		t.Fatalf("agentHost(nil) = %v, %v; want no host and Docker unavailable", h, err)
	}
}
