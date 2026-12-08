package cli

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kedgr/internal/agent"
	"kedgr/internal/state"
)

// An agent that cannot read its registered servers, here from a corrupt cluster store, refuses to start before it listens,
// rather than serve without them. The busy listen address shows the order: an agent that got to listening would say so.
func TestAgentStartRefusesUnreadableServers(t *testing.T) {
	a := newAliasFixture(t)
	a.add(t, "shop", filepath.Join(a.root, "shop", "state"), filepath.Join(a.root, "shop", "key"))
	a.key(t, a.file.Environments[0].KeyFile)
	a.holdListenAddress(t)
	if err := os.Mkdir(a.file.Cluster.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.file.Cluster.StateDir, "state.db"), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, errout := a.run(t)
	if code != 1 || !strings.Contains(errout, `msg="cannot read registered servers"`) || strings.Contains(errout, "cannot listen") {
		t.Fatalf("exit %d, stderr %q, want exit 1 and cannot read registered servers", code, errout)
	}
}

// A cluster store with only one of its two owner rows is not unclaimed: Claim would refuse it, so the agent refuses to
// start before it listens rather than read it as a store with no servers.
func TestAgentStartRefusesAHalfClaimedClusterStore(t *testing.T) {
	a := newAliasFixture(t)
	a.add(t, "shop", filepath.Join(a.root, "shop", "state"), filepath.Join(a.root, "shop", "key"))
	a.key(t, a.file.Environments[0].KeyFile)
	a.holdListenAddress(t)
	if err := os.Mkdir(a.file.Cluster.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := state.CopyTestDatabase(a.file.Cluster.StateDir); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(a.file.Cluster.StateDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `INSERT INTO metadata VALUES('project',?)`, []byte(agent.ClusterProject))
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	code, errout := a.run(t)
	if code != 1 || !strings.Contains(errout, `msg="cannot read registered servers"`) || strings.Contains(errout, "cannot listen") {
		t.Fatalf("exit %d, stderr %q, want exit 1 and cannot read registered servers", code, errout)
	}
}
