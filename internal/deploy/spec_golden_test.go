package deploy

import (
	"bytes"
	"encoding/json"
	"flag"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"kedgr/internal/manifest"
)

var updateSpecs = flag.Bool("update", false, "rewrite the service spec golden files")

// specFixtures are manifests of the deploy tests, by name. Each role of an image app of each has a golden service spec.
func specFixtures(t *testing.T) map[string]manifest.Manifest {
	return map[string]manifest.Manifest{
		"api":        apiManifest(nil),
		"apirole":    apiRoleManifest("30s"),
		"budget":     budgetManifest(),
		"docker":     dockerManifest(map[string]string{"MODE": "fast"}),
		"imagedb":    imageDB(),
		"ingress":    ingressManifest(t, ""),
		"legacydata": legacyDataManifest(),
		"plain":      plainManifest(t),
		"progress":   progressManifest(2, true),
		"ready":      readyManifest(true, nil),
		"release":    releaseManifest(),
		"revert":     revertManifest(),
		"run":        runManifest("web", "worker"),
		"template":   templateManifest(),
		"tworole":    twoRoleManifest(t),
		"uptime":     uptimeManifest("30s", "5m"),
		"web":        webManifest("30s", nil),
		"webwith":    webWith(map[string]string{"MODE": "fast"}, 2),
	}
}

// A role's placement becomes Swarm constraints on node labels: its server's kedgr.server label, or each label in key
// order, so a re-plan gives the same bytes. Constraints never name a node by its hostname or ID.
func TestSpecConstraints(t *testing.T) {
	m, err := manifest.DecodeJSON([]byte(`{"project":"demo","network":"overlay","apps":{"api":{"kind":"image","image":"ghcr.io/acme/api",` +
		`"placement":{"labels":{"zone":"a","tier":"api"}},"roles":{"web":{}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		where manifest.Where
		want  string
	}{
		"server": {manifest.OnServer{Server: "api1"}, `"Placement":{"Constraints":["node.labels.kedgr.server==api1"]}`},
		"labels": {m.RoleWhere("api", "web"), `"Placement":{"Constraints":["node.labels.tier==api","node.labels.zone==a"]}`},
	} {
		t.Run(name, func(t *testing.T) {
			spec, err := serviceSpec("test", "demo", "api", "web", m.ServiceName("test", "api", "web"), "op-1", "net-1", "ghcr.io/acme/api@sha256:"+strings.Repeat("a", 64),
				func(v string) string { return m.VolumeName("test", v) }, nil, m.Apps["api"].Roles["web"], tc.where, "stop-first", "30s",
				json.RawMessage(`{"Test":["CMD","true"]}`), "json-file")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(spec), `"Placement"`); got != 1 || !strings.Contains(string(spec), tc.want) {
				t.Errorf("spec %s, want one %s", spec, tc.want)
			}
		})
	}
}

// The service spec of every fixture role, with no placement, is the one in testdata/specs byte for byte, so a placement
// that the manifest does not write changes no spec a deploy sends. go test -run TestSpecWithoutPlacementIsUnchanged
// -args -update rewrites the files.
func TestSpecWithoutPlacementIsUnchanged(t *testing.T) {
	dir := filepath.Join("testdata", "specs")
	health := json.RawMessage(`{"Test":["CMD","true"],"Interval":5000000000}`)
	image := "example/app@sha256:" + strings.Repeat("a", 64)
	fixtures := specFixtures(t)
	written := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(fixtures)) {
		m := fixtures[name]
		for _, app := range slices.Sorted(maps.Keys(m.Apps)) {
			a := m.Apps[app]
			if a.Kind != "image" {
				continue
			}
			var values []string
			for _, k := range slices.Sorted(maps.Keys(a.Env.Plain)) {
				values = append(values, k+"="+a.Env.Plain[k])
			}
			for _, role := range slices.Sorted(maps.Keys(a.Roles)) {
				order, _ := a.UpdateOrder(role)
				spec, err := serviceSpec("test", m.Project, app, role, m.ServiceName("test", app, role), "op-1", "net-1", image,
					func(v string) string { return m.VolumeName("test", v) }, values, a.Roles[role], manifest.Anywhere{}, order, deployDrainTimeout(a), health, "json-file")
				if err != nil {
					t.Fatalf("%s %s/%s: %v", name, app, role, err)
				}
				file := name + "-" + app + "-" + role + ".golden"
				written[file] = true
				got := append(spec, '\n')
				path := filepath.Join(dir, file)
				if *updateSpecs {
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, got, 0o644); err != nil {
						t.Fatal(err)
					}
					continue
				}
				want, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s:\n got %s\nwant %s", path, got, want)
				}
			}
		}
	}
	// A golden that no fixture role writes is a role that went away.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !written[e.Name()] {
			t.Errorf("%s is no fixture role's spec", filepath.Join(dir, e.Name()))
		}
	}
}
