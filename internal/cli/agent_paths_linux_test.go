package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berthy/internal/agent"
	"berthy/internal/scope"
)

func TestAgentRefusesEnvironmentsThatAliasThroughASymlinkBeforeOpeningAStore(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(filepath.Join(real, "shop"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	// A busy address makes an agent that got past the check stop instead of serving.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	f := agent.File{Listen: busy.Addr().String(), DockerSocket: filepath.Join(root, "no-docker"),
		Cluster: agent.ClusterConfig{StateDir: filepath.Join(root, "cluster-state"), KeyFile: filepath.Join(root, "cluster-key")}}
	hosted := func(id scope.ID, stateDir, keyFile string) agent.Hosted {
		_, digest, err := agent.NewToken(id)
		if err != nil {
			t.Fatal(err)
		}
		return agent.Hosted{Project: id.Project, Environment: id.Environment, StateDir: stateDir, KeyFile: keyFile,
			Tokens: []agent.Token{{Name: "reader", Scope: "read", Digest: digest}}}
	}
	f.Environments = []agent.Hosted{
		hosted(scope.ID{Project: "shop", Environment: "prod"}, filepath.Join(real, "shop", "state"), filepath.Join(real, "shop", "key")),
		hosted(scope.ID{Project: "other", Environment: "prod"}, filepath.Join(root, "other", "state"), filepath.Join(link, "shop", "key.next")),
	}
	for _, key := range []string{f.Cluster.KeyFile, f.Environments[0].KeyFile, f.Environments[1].KeyFile} {
		if err := os.WriteFile(key, bytes.Repeat([]byte{3}, 32), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, "agent.json")
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var errout bytes.Buffer
	code := Run([]string{"agent", "--config", config}, io.Discard, &errout)
	if code != 1 || strings.TrimSpace(errout.String()) != "hosted environment paths overlap: shop/prod and other/prod" {
		t.Fatalf("exit %d, stderr %q", code, errout.String())
	}
	for _, dir := range []string{f.Cluster.StateDir, f.Environments[0].StateDir, f.Environments[1].StateDir} {
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s exists after the refusal: %v", dir, err)
		}
	}
	if _, err := os.Stat(f.Environments[1].KeyFile); err != nil {
		t.Errorf("the aliased key.next: %v", err)
	}
}
