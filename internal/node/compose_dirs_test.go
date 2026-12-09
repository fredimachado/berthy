package node

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"kedgr/internal/nodeproto"
)

// secretSentinel is a value the tests ship as a secret and then look for under the whole Compose root.
const secretSentinel = "sentinel-secret-5d1f0c"

// holdsSentinel names the files under root whose bytes hold secretSentinel.
func holdsSentinel(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte(secretSentinel)) {
			found = append(found, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// secretFiles is a project's files with the sentinel in its .env and in a file secret, and the names given after them.
func secretFiles(names ...string) []nodeproto.ComposeFile {
	files := []nodeproto.ComposeFile{
		{Name: "compose.yaml", Data: []byte("services: {}\n")},
		{Name: ".env", Data: []byte("TOKEN='" + secretSentinel + "'\n")},
		{Name: "secrets/token", Data: []byte(secretSentinel)},
	}
	for _, n := range names {
		files = append(files, nodeproto.ComposeFile{Name: n, Data: []byte(n)})
	}
	return files
}

// The secrets a request ships do not outlive it anywhere under the Compose root (4d review F2, F3): not after a dry run's
// config and hash, which stage the files and write override files and registry auth for the run; not after an app's
// removal, whose config stages the files before its forget down; not after a write that fails partway, in the stage or
// in the run's directory; and not after a node stopped during a request, which a fresh handler clears before it serves.
func TestComposeLeavesNoSecretUnderTheRoot(t *testing.T) {
	auth := []byte(`{"auths":{"r.example":{"auth":"` + secretSentinel + `"}}}`)
	extra := []nodeproto.ComposeFile{{Name: "pins.yaml", Data: []byte("# " + secretSentinel + "\n")}}
	request := func(kind string, files []nodeproto.ComposeFile) nodeproto.ComposeRequest {
		return nodeproto.ComposeRequest{Project: "shop", Command: nodeproto.ComposeCommand{Kind: kind}, Files: files, Extra: extra, DockerConfig: auth}
	}
	t.Run("dry run", func(t *testing.T) {
		root := t.TempDir()
		h := composeHandler(t, newFakeDocker(t), root)
		for _, kind := range []string{"config", "hash"} {
			if code, result, body := runCompose(t, h, request(kind, secretFiles())); code != http.StatusOK || result.Exit != 0 {
				t.Fatalf("%s: %d %s", kind, code, body)
			}
		}
		if found := holdsSentinel(t, root); len(found) > 0 {
			t.Errorf("after a dry run the root holds the secret in %q", found)
		}
	})
	t.Run("removal", func(t *testing.T) {
		root := t.TempDir()
		h := composeHandler(t, newFakeDocker(t), root)
		for _, r := range []nodeproto.ComposeRequest{
			request("up", secretFiles()), request("config", secretFiles()),
			{Project: "shop", Command: nodeproto.ComposeCommand{Kind: "down", Forget: true}, Files: secretFiles(), DockerConfig: auth},
		} {
			r.Command.Mode = map[string]string{"up": "replace"}[r.Command.Kind]
			if code, result, body := runCompose(t, h, r); code != http.StatusOK || result.Exit != 0 {
				t.Fatalf("%s: %d %s", r.Command.Kind, code, body)
			}
		}
		if found := holdsSentinel(t, root); len(found) > 0 {
			t.Errorf("after the app's removal the root holds the secret in %q", found)
		}
	})
	t.Run("a write that fails partway", func(t *testing.T) {
		root := t.TempDir()
		h := composeHandler(t, newFakeDocker(t), root)
		// The second file needs secrets/token to be a directory, which the first made a file: its write fails.
		broken := append(secretFiles(), nodeproto.ComposeFile{Name: "secrets/token/x", Data: []byte("x")})
		brokenExtra := append(slices.Clone(extra), nodeproto.ComposeFile{Name: "pins.yaml/x", Data: []byte("x")})
		for _, r := range []nodeproto.ComposeRequest{
			request("config", broken), request("up", broken),
			{Project: "shop", Command: nodeproto.ComposeCommand{Kind: "config"}, Files: secretFiles(), Extra: brokenExtra, DockerConfig: auth},
		} {
			r.Command.Mode = map[string]string{"up": "replace"}[r.Command.Kind]
			if code, _, body := runCompose(t, h, r); code != http.StatusInternalServerError {
				t.Fatalf("%s with a broken file: %d %s, want 500", r.Command.Kind, code, body)
			}
		}
		if c := calls(t, root); len(c) != 0 {
			t.Errorf("Compose ran %q", c)
		}
		if found := holdsSentinel(t, root); len(found) > 0 {
			t.Errorf("after failed writes the root holds the secret in %q", found)
		}
	})
	t.Run("a node stopped during a request", func(t *testing.T) {
		root := t.TempDir()
		for _, dir := range []string{"shop.stage", "shop.run/auth", "shop.run/extra", "shop.next", "cart"} {
			if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
				t.Fatal(err)
			}
		}
		for _, f := range []string{"shop.stage/.env", "shop.run/auth/config.json", "shop.run/extra/pins.yaml", "shop.next/.env"} {
			if err := os.WriteFile(filepath.Join(root, f), []byte(secretSentinel), 0600); err != nil {
				t.Fatal(err)
			}
		}
		composeHandler(t, newFakeDocker(t), root)
		if found := holdsSentinel(t, root); len(found) > 0 {
			t.Errorf("a fresh handler left the secret in %q", found)
		}
		entries, err := os.ReadDir(root)
		if err != nil || len(entries) != 1 || entries[0].Name() != "cart" {
			t.Errorf("the root holds %v %v, want the deployed project cart only", entries, err)
		}
	})
}

// An up keeps the project's previous directory until Compose up exits 0 (4d review F4). A failed up puts it back, with
// the project still Kedgr's; a failed first up leaves no directory, so the project is not Kedgr's. A node stopped during
// an up comes back with the previous directory.
func TestComposeFailedUpKeepsThePreviousFiles(t *testing.T) {
	root := t.TempDir()
	docker := newFakeDocker(t)
	const container = "c0ffee0000000000000000000000000000000000000000000000000000000001"
	docker.addContainer(container, map[string]string{"com.docker.compose.project": "shop"})
	h := composeHandler(t, docker, root)
	dir := filepath.Join(root, "shop")
	owned := func(h http.Handler) int {
		return serve(h, http.MethodGet, "/v1.44/containers/"+container+"/json", authorized()).Code
	}
	up := func(files ...string) nodeproto.ComposeResult {
		t.Helper()
		code, result, body := runCompose(t, h, nodeproto.ComposeRequest{Project: "shop", Command: nodeproto.ComposeCommand{Kind: "up", Mode: "replace"}, Files: composeFiles(files...)})
		if code != http.StatusOK {
			t.Fatalf("up: %d %s", code, body)
		}
		return result
	}
	if r := up("fail-up"); r.Exit != 4 {
		t.Fatalf("a failing first up: %+v, want exit 4", r)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 1 || owned(h) != http.StatusForbidden { //nolint:errcheck // The listing is what the test reads.
		t.Fatalf("a failed first up left %v, owned %d; want the call log only and no ownership", entries, owned(h))
	}
	if r := up("old.txt"); r.Exit != 0 {
		t.Fatalf("up: %+v", r)
	}
	if r := up("new.txt", "fail-up"); r.Exit != 4 {
		t.Fatalf("a failing up: %+v, want exit 4", r)
	}
	files := func() []string {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	if got := files(); !slices.Equal(got, []string{".env", "compose.yaml", "old.txt"}) || owned(h) != http.StatusOK {
		t.Fatalf("after a failed up the project holds %q, owned %d; want the previous up's files, still Kedgr's", got, owned(h))
	}
	if entries, _ := os.ReadDir(root); len(entries) != 2 { //nolint:errcheck // The listing is what the test reads.
		t.Errorf("after a failed up the root holds %v, want the project and the call log", entries)
	}
	// A node stopped after the candidate replaced the project, before Compose answered.
	if err := os.Rename(dir, dir+".prev"); err != nil {
		t.Fatal(err)
	}
	if err := writeDir(dir, composeFiles("candidate.txt")); err != nil {
		t.Fatal(err)
	}
	fresh := composeHandler(t, docker, root)
	if got := files(); !slices.Equal(got, []string{".env", "compose.yaml", "old.txt"}) || owned(fresh) != http.StatusOK {
		t.Fatalf("after an interrupted up the project holds %q, owned %d; want the previous files", got, owned(fresh))
	}
	// A node stopped between moving the project aside and installing the candidate.
	if err := os.Rename(dir, dir+".prev"); err != nil {
		t.Fatal(err)
	}
	composeHandler(t, docker, root)
	if got := files(); !slices.Equal(got, []string{".env", "compose.yaml", "old.txt"}) {
		t.Fatalf("after an up interrupted before its candidate the project holds %q, want the previous files", got)
	}
	// An up that succeeds keeps nothing of the directory it replaced.
	if r := up("new.txt"); r.Exit != 0 {
		t.Fatalf("up: %+v", r)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 2 || !slices.Equal(files(), []string{".env", "compose.yaml", "new.txt"}) { //nolint:errcheck // The listing is what the test reads.
		t.Errorf("after a successful up the root holds %v and the project %q, want the project with the new files and the call log", entries, files())
	}
}

// A deployed project's entry must be a real directory (4d review F6): a symlink, even to a directory of the right shape,
// or a file there is refused before Compose runs, for every command, and nothing is written.
func TestComposeRefusesAProjectEntryThatIsNotADirectory(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(t *testing.T, p string)
	}{
		{"a symlink", func(t *testing.T, p string) {
			target := t.TempDir()
			if err := writeDir(filepath.Join(target, "shop"), composeFiles()); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(target, "shop"), p); err != nil {
				t.Skipf("cannot make a symlink here: %v", err)
			}
		}},
		{"a file", func(t *testing.T, p string) {
			if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.make(t, filepath.Join(root, "shop"))
			h := composeHandler(t, newFakeDocker(t), root)
			for _, kind := range []string{"config", "hash", "up", "restart", "ps", "down"} {
				mode := map[string]string{"up": "replace"}[kind]
				code, _, body := runCompose(t, h, nodeproto.ComposeRequest{Project: "shop", Command: nodeproto.ComposeCommand{Kind: kind, Mode: mode}, Files: composeFiles()})
				if code != http.StatusInternalServerError {
					t.Errorf("%s: %d %s, want 500", kind, code, body)
				}
			}
			if c := calls(t, root); len(c) != 0 {
				t.Errorf("Compose ran %q", c)
			}
			if entries, _ := os.ReadDir(root); len(entries) != 1 { //nolint:errcheck // The listing is what the test reads.
				t.Errorf("the root holds %v, want the entry only", entries)
			}
		})
	}
}

// An install makes the request's files the project's directory, as an up does, without running Compose: the project is
// Kedgr's afterwards and a restart runs in it. It replaces a previous directory whole (4d review F7).
func TestComposeInstallMakesTheProjectRestartable(t *testing.T) {
	root := t.TempDir()
	docker := newFakeDocker(t)
	const container = "c0ffee0000000000000000000000000000000000000000000000000000000001"
	docker.addContainer(container, map[string]string{"com.docker.compose.project": "shop"})
	h := composeHandler(t, docker, root)
	dir := filepath.Join(root, "shop")
	install := func(files ...string) {
		t.Helper()
		code, result, body := runCompose(t, h, nodeproto.ComposeRequest{Project: "shop", Command: nodeproto.ComposeCommand{Kind: "install"}, Files: composeFiles(files...)})
		if code != http.StatusOK || result.Exit != 0 {
			t.Fatalf("install: %d %s", code, body)
		}
	}
	install("old.txt")
	install("new.txt")
	if c := calls(t, root); len(c) != 0 {
		t.Errorf("an install ran Compose: %q", c)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{".env", "compose.yaml", "new.txt"}) {
		t.Errorf("the project holds %q, want the second install's files", names)
	}
	if code := serve(h, http.MethodGet, "/v1.44/containers/"+container+"/json", authorized()).Code; code != http.StatusOK {
		t.Errorf("the installed project's container: %d, want Kedgr's", code)
	}
	code, result, body := runCompose(t, h, nodeproto.ComposeRequest{Project: "shop", Command: nodeproto.ComposeCommand{Kind: "restart"}, Files: composeFiles()})
	var c composeCall
	if code != http.StatusOK || result.Exit != 0 || json.Unmarshal(result.Stdout, &c) != nil || c.Dir != dir {
		t.Fatalf("restart after install: %d %s, want a run in the project's directory", code, body)
	}
}
