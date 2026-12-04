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
	"syscall"
	"testing"

	"berthy/internal/agent"
	"berthy/internal/scope"
	"berthy/internal/state"
)

// aliasFixture holds an agent config and its state paths in a temp directory.
type aliasFixture struct {
	root string
	file agent.File
}

func newAliasFixture(t *testing.T) *aliasFixture {
	t.Helper()
	root := t.TempDir()
	return &aliasFixture{root: root, file: agent.File{Listen: "127.0.0.1:7710", DockerSocket: filepath.Join(root, "no-docker"),
		Cluster: agent.ClusterConfig{StateDir: filepath.Join(root, "cluster-state"), KeyFile: filepath.Join(root, "cluster-key")}}}
}

func (a *aliasFixture) holdListenAddress(t *testing.T) {
	t.Helper()
	// A busy address makes an agent that got past the check stop instead of serving.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { busy.Close() })
	a.file.Listen = busy.Addr().String()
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

// run writes agent.json and runs the agent command with it. It returns the exit code and standard error.
func (a *aliasFixture) run(t *testing.T) (int, string) {
	t.Helper()
	if err := os.WriteFile(a.file.Cluster.KeyFile, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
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
	return code, errout.String()
}

// refused runs the agent command and asserts that it refuses with want before it opens any store: a state directory that
// did not exist still does not, and one that did is still empty. Each file of survive must still be there.
func (a *aliasFixture) refused(t *testing.T, want string, survive ...string) {
	t.Helper()
	a.holdListenAddress(t)
	dirs := []string{a.file.Cluster.StateDir}
	for _, h := range a.file.Environments {
		dirs = append(dirs, h.StateDir)
	}
	existed := map[string]bool{}
	for _, dir := range dirs {
		_, err := os.Lstat(dir)
		existed[dir] = err == nil
	}
	if code, errout := a.run(t); code != 1 || strings.TrimSpace(errout) != want {
		t.Errorf("exit %d, stderr %q, want %q", code, errout, want)
	}
	for _, dir := range dirs {
		if !existed[dir] {
			if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s exists after the refusal: %v", dir, err)
			}
		} else if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Errorf("%s changed before the refusal: %v %v", dir, entries, err)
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
// The agent refuses it before it opens a store. Its .. follows a symlink, so the cleaned spelling means another place.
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
	a.refused(t, "other/prod has a state_dir or key_file whose .. follows a symlink: write it without a .. component", filepath.Join(data, "keys", "prod.next"))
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

// dotDotFixture has srv/hosted as a symlink to data/envs, and both data/hosted/state and data/envs/state present.
func dotDotFixture(t *testing.T) (*aliasFixture, string) {
	t.Helper()
	a := newAliasFixture(t)
	data := filepath.Join(a.root, "data")
	for _, dir := range []string{filepath.Join(data, "hosted", "state"), filepath.Join(data, "envs", "state")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	a.symlink(t, filepath.Join(data, "envs"), filepath.Join(a.root, "srv", "hosted"))
	return a, data
}

// The kernel reads srv/hosted/../hosted/state as data/hosted/state, which is apart from data/envs/state. The store opens
// filepath.Join(state_dir, "state.db"), which cleans the .. first: srv/hosted/state/state.db, that is data/envs/state. So
// the agent refuses the spelling before it opens either store.
func TestAgentRefusesAStateDirWhoseDotDotFollowsASymlink(t *testing.T) {
	a, data := dotDotFixture(t)
	a.add(t, "shop", a.root+"/srv/hosted/../hosted/state", filepath.Join(data, "keys", "shop"))
	a.add(t, "other", filepath.Join(data, "envs", "state"), filepath.Join(data, "keys", "other"))
	a.key(t, a.file.Environments[0].KeyFile)
	a.key(t, a.file.Environments[1].KeyFile)
	a.refused(t, "shop/prod has a state_dir or key_file whose .. follows a symlink: write it without a .. component")
}

// A .. that follows no symlink means the same directory either way, so the agent opens the store there.
func TestAgentAcceptsADotDotThatFollowsNoSymlink(t *testing.T) {
	a, data := dotDotFixture(t)
	a.add(t, "shop", filepath.Join(data, "hosted")+"/../envs/state", filepath.Join(data, "keys", "shop"))
	a.key(t, a.file.Environments[0].KeyFile)
	if err := os.Mkdir(a.file.Cluster.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := state.CopyTestDatabase(a.file.Cluster.StateDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.file.Cluster.KeyFile, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.file.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := a.file.ValidateResolved(agent.ResolveLocal); err != nil {
		t.Fatal(err)
	}
	// The opener must create the database at the accepted path.
	state.AllowFreshDatabase(t, a.file.Environments[0].StateDir)
	host, err := agent.Open(agent.Shared{Log: a.file.NewLogger(t.Output())}, a.file)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	if _, err := os.Stat(filepath.Join(data, "envs", "state", "state.db")); err != nil {
		t.Fatalf("the store did not open in data/envs/state: %v", err)
	}
}

func TestAgentBindFailure(t *testing.T) {
	for _, name := range []string{"address unavailable", "address in use"} {
		t.Run(name, func(t *testing.T) {
			a := newAliasFixture(t)
			a.file.LogFormat = "json"
			if name == "address unavailable" {
				// Agent config requires a private, loopback or VPN address.
				a.file.Listen = "192.168.255.254:7710"
				probe, err := net.Listen("tcp", a.file.Listen)
				if err == nil {
					probe.Close()
				}
				if !errors.Is(err, syscall.EADDRNOTAVAIL) {
					t.Skipf("test requires an unavailable local address, got %v", err)
				}
			} else {
				a.holdListenAddress(t)
			}
			stateDir := filepath.Join(a.root, "env-state")
			keyFile := filepath.Join(a.root, "env-key")
			a.add(t, "shop", stateDir, keyFile)
			a.key(t, keyFile)
			if err := os.Mkdir(a.file.Cluster.StateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := state.CopyTestDatabase(a.file.Cluster.StateDir); err != nil {
				t.Fatal(err)
			}

			want := "cannot listen on " + a.file.Listen + ": another process is using it"
			if name == "address unavailable" {
				want = `cannot listen on 192.168.255.254:7710: this server does not have that address; if its address changed, give it back (see "The server's address changed" in the user guide)`
			}
			code, logs := a.run(t)
			if code != 1 {
				t.Errorf("exit = %d, want 1", code)
			}
			var record map[string]any
			if err := json.Unmarshal([]byte(logs), &record); err != nil || len(record) != 3 || record["level"] != "ERROR" || record["msg"] != want {
				t.Errorf("want one ERROR record with message %q, got:\n%s", want, logs)
			}
			if _, err := os.Stat(stateDir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("environment state directory should be absent after bind failure: stat = %v", err)
			}
		})
	}
}
