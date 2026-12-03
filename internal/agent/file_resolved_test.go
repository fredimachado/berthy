package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// srvHosted resolves paths as a server where /srv/hosted is a symlink to /var/lib/berthy/environments.
func srvHosted(p string) (string, error) {
	if rest, ok := strings.CutPrefix(p, "/srv/hosted/"); ok {
		return "/var/lib/berthy/environments/" + rest, nil
	}
	return p, nil
}

func TestFileValidateResolvedRefusesPathsThatAliasThroughASymlink(t *testing.T) {
	shop := testHosted("shop", "prod", "shop-prod")
	shop.StateDir = "/var/lib/berthy/environments/shop/prod/state"
	shop.KeyFile = "/var/lib/berthy/environments/shop/prod/key"
	keyAlias := testHosted("other", "prod", "other-prod")
	keyAlias.KeyFile = "/srv/hosted/shop/prod/key.next"
	stateAlias := testHosted("other", "prod", "other-prod")
	stateAlias.StateDir = "/srv/hosted/shop/prod/state"
	clusterAlias := testFile(shop)
	clusterAlias.Cluster.StateDir = "/srv/hosted/shop"
	for _, tc := range []struct {
		name string
		file File
		want string
	}{
		{"a key file on another environment's key.next", testFile(shop, keyAlias), "hosted environment paths overlap: shop/prod and other/prod"},
		{"a key file on another environment's key.next, reversed", testFile(keyAlias, shop), "hosted environment paths overlap: other/prod and shop/prod"},
		{"a state directory on another environment's", testFile(shop, stateAlias), "duplicate state_dir"},
		{"the cluster state around an environment", clusterAlias, "cluster and hosted environment paths overlap: shop/prod"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.file.Validate(); err != nil {
				t.Fatalf("the unresolved paths must not overlap: %v", err)
			}
			err := tc.file.ValidateResolved(srvHosted)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	if err := testFile(shop, testHosted("shop", "dev", "shop-dev")).ValidateResolved(srvHosted); err != nil {
		t.Fatalf("paths that do not alias: %v", err)
	}
}

func TestFileValidateResolvedNamesTheEnvironmentItCannotResolve(t *testing.T) {
	shop := testHosted("shop", "prod", "shop-prod")
	broken := errors.New("too many levels of symbolic links")
	err := testFile(shop).ValidateResolved(func(p string) (string, error) {
		if p == shop.KeyFile {
			return "", broken
		}
		return p, nil
	})
	if err == nil || !errors.Is(err, broken) || !strings.HasPrefix(err.Error(), "cannot resolve the paths of shop/prod: ") {
		t.Fatalf("got %v", err)
	}
	err = testFile(shop).ValidateResolved(func(p string) (string, error) {
		if strings.Contains(p, "cluster") {
			return "", broken
		}
		return p, nil
	})
	if err == nil || !strings.HasPrefix(err.Error(), "cannot resolve the cluster paths: ") {
		t.Fatalf("got %v", err)
	}
}

func TestResolveLocalFollowsSymlinksOfExistingAncestors(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	dangling := filepath.Join(root, "dangling")
	if err := os.Symlink(filepath.Join(root, "later"), dangling); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ in, want string }{
		{link, real},
		{filepath.Join(link, "shop", "prod", "key.next"), filepath.Join(real, "shop", "prod", "key.next")},
		{filepath.Join(dangling, "shop", "key"), filepath.Join(root, "later", "shop", "key")},
		{filepath.Join(root, "absent", "key"), filepath.Join(root, "absent", "key")},
	} {
		got, err := ResolveLocal(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ResolveLocal(%s) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}
