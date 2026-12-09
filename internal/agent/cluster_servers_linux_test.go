package agent

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"kedgr/internal/state"
)

// ReadServers gives engine.New each registered server of the cluster store, with its address and token. An unclaimed
// store and a claimed store with no servers have none.
func TestReadServersGivesEachRegisteredServer(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	c := ClusterConfig{StateDir: filepath.Join(dir, "cluster"), KeyFile: filepath.Join(dir, "cluster.key")}
	if err := os.Mkdir(c.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The migrated template opens with the zero key.
	if err := os.WriteFile(c.KeyFile, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := state.CopyTestDatabase(c.StateDir); err != nil {
		t.Fatal(err)
	}
	// A store nobody has claimed yet, as a start that stopped before OpenCluster claimed it leaves, has no servers.
	if remotes, err := ReadServers(ctx, c); err != nil || remotes != nil {
		t.Fatalf("ReadServers of an unclaimed store = %+v, %v, want none", remotes, err)
	}
	s, err := state.OpenForTest(c.StateDir, c.KeyFile, ClusterEnvironment)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Claim(ctx, ClusterProject); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if remotes, err := ReadServers(ctx, c); err != nil || len(remotes) != 0 {
		t.Fatalf("ReadServers of a store without servers = %+v, %v", remotes, err)
	}
	const nodeID = "abcdefghijklmnopqrstuvwxy"
	address := netip.MustParseAddrPort("10.0.0.5:7711")
	if err := RegisterServer(ctx, c, nodeID, address, []byte("node token")); err != nil {
		t.Fatal(err)
	}
	remotes, err := ReadServers(ctx, c)
	if err != nil || len(remotes) != 1 || remotes[0].NodeID != nodeID || remotes[0].Address != address || string(remotes[0].Token) != "node token" {
		t.Fatalf("ReadServers = %+v, %v, want the registered server", remotes, err)
	}
}
