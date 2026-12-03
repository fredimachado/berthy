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

// aliasFixture is an agent.json of two environments in a temp directory, run by the agent command.
type aliasFixture struct {
	root string
	file agent.File
}

func newAliasFixture(t *testing.T) *aliasFixture {
	t.Helper()
	root := t.TempDir()
	// A busy address makes an agent that got past the check stop instead of serving.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { busy.Close() })
	return &aliasFixture{root: root, file: agent.File{Listen: busy.Addr().String(), DockerSocket: filepath.Join(root, "no-docker"),
		Cluster: agent.ClusterConfig{StateDir: filepath.Join(root, "cluster-state"), KeyFile: filepath.Join(root, "cluster-key")}}}
}

// add adds an environment with a read token and stateDir and keyFile as given.
func (a *aliasFixture) add(t *testing.T, project, stateDir, keyFile string) {
	t.Helper()
	id := scope.ID{Project: project, Environment: "prod"}
	_, digest, err := agent.NewToken(id)
	if err != nil {
		t.Fatal(err)
	}
	a.file.Environments = append(a.file.Environments, agent.Hosted{Project: id.Project, Environment: id.Environment,
		StateDir: stateDir, KeyFile: keyFile, Tokens: []agent.Token{{Name: "reader", Scope: "read", Digest: digest}}})
}

// key writes a 32-byte key at p, under the fixture's root when p is relative.
func (a *aliasFixture) key(t *testing.T, p string) {
	t.Helper()
	if !filepath.IsAbs(p) {
		p = filepath.Join(a.root, p)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, bytes.Repeat([]byte{3}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (a *aliasFixture) symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// refused runs the agent command and asserts that it refuses with want before any state directory exists, and that each
// file of survive is still there.
func (a *aliasFixture) refused(t *testing.T, want string, survive ...string) {
	t.Helper()
	a.key(t, a.file.Cluster.KeyFile)
	raw, err := json.Marshal(a.file)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(a.root, "agent.json")
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var errout bytes.Buffer
	code := Run([]string{"agent", "--config", config}, io.Discard, &errout)
	if code != 1 || strings.TrimSpace(errout.String()) != want {
		t.Errorf("exit %d, stderr %q, want %q", code, errout.String(), want)
	}
	dirs := []string{a.file.Cluster.StateDir}
	for _, h := range a.file.Environments {
		dirs = append(dirs, h.StateDir)
	}
	for _, dir := range dirs {
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s exists after the refusal: %v", dir, err)
		}
	}
	for _, p := range survive {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s did not survive: %v", p, err)
		}
	}
}

func TestAgentRefusesEnvironmentsThatAliasThroughASymlinkBeforeOpeningAStore(t *testing.T) {
	a := newAliasFixture(t)
	real, link := filepath.Join(a.root, "real"), filepath.Join(a.root, "link")
	a.symlink(t, real, link)
	a.add(t, "shop", filepath.Join(real, "shop", "state"), filepath.Join(real, "shop", "key"))
	a.add(t, "other", filepath.Join(a.root, "other", "state"), filepath.Join(link, "shop", "key.next"))
	a.key(t, a.file.Environments[0].KeyFile)
	a.key(t, a.file.Environments[1].KeyFile)
	a.refused(t, "hosted environment paths overlap: shop/prod and other/prod", filepath.Join(real, "shop", "key.next"))
}

// The kernel follows srv/hosted before it applies the .., so the second key is data/keys/prod.next, not srv/keys/prod.next.
func TestAgentRefusesAKeyThatAliasesThroughASymlinkFollowedByDotDot(t *testing.T) {
	a := newAliasFixture(t)
	data := filepath.Join(a.root, "data")
	if err := os.MkdirAll(filepath.Join(data, "envs"), 0o700); err != nil {
		t.Fatal(err)
	}
	a.symlink(t, filepath.Join(data, "envs"), filepath.Join(a.root, "srv", "hosted"))
	a.add(t, "shop", filepath.Join(data, "envs", "shop"), filepath.Join(data, "keys", "prod"))
	a.add(t, "other", filepath.Join(data, "envs", "other"), a.root+"/srv/hosted/../keys/prod.next")
	a.key(t, a.file.Environments[0].KeyFile)
	a.key(t, filepath.Join(data, "keys", "prod.next"))
	a.refused(t, "hosted environment paths overlap: shop/prod and other/prod", filepath.Join(data, "keys", "prod.next"))
}

// A relative key file is the agent's working directory's: keys/prod there is the absolute key's base.
func TestAgentRefusesARelativeKeyThatAliasesAnAbsoluteRotationFile(t *testing.T) {
	a := newAliasFixture(t)
	t.Chdir(a.root)
	a.add(t, "shop", filepath.Join(a.root, "shop", "state"), "keys/prod")
	a.add(t, "other", filepath.Join(a.root, "other", "state"), filepath.Join(a.root, "keys", "prod.next"))
	a.key(t, "keys/prod")
	a.key(t, filepath.Join(a.root, "keys", "prod.next"))
	a.refused(t, "hosted environment paths overlap: shop/prod and other/prod", filepath.Join(a.root, "keys", "prod.next"))
}
