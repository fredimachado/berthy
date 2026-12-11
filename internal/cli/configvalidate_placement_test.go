package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// placementManifest lists two servers and an image app whose web role mounts a volume; role is the rest of that role's block.
func placementManifest(role string) string {
	return `project: demo
network: demo
servers:
  a:
    ssh: ops@10.0.0.5
    address: 10.0.0.5
    agent: true
  b:
    ssh: ops@10.0.0.6
    address: 10.0.0.6
apps:
  api:
    kind: image
    image: ghcr.io/acme/api
    roles:
      web:
        command: ["serve"]
        volumes: ["data:/data"]
` + role
}

// kedgr config validate reports a role with data that names no server, with its file and the line of the role, and exits 1; once the
// role names its server, the manifest is valid.
func TestConfigValidatePlacement(t *testing.T) {
	var out, errs bytes.Buffer
	code := Run([]string{"config", "validate", "-e", "dev", "--manifest-dir", writeAliasDir(t, placementManifest(""))}, &out, &errs)
	want := "kedgr.yml:16:7: apps.api.roles.web.placement: an app with data must name its server in a cluster of several servers"
	if code != 1 || out.Len() != 0 || !strings.Contains(errs.String(), want) {
		t.Errorf("exit %d, stdout %q, stderr %q; want exit 1 and %q", code, out.String(), errs.String(), want)
	}
	out.Reset()
	errs.Reset()
	pinned := placementManifest("        placement:\n          server: a\n")
	if code := Run([]string{"config", "validate", "-e", "dev", "--manifest-dir", writeAliasDir(t, pinned)}, &out, &errs); code != 0 || out.String() != "manifest valid\n" {
		t.Errorf("pinned: exit %d, stdout %q, stderr %q", code, out.String(), errs.String())
	}
}

// A v2.1.0-shaped manifest lists several servers without agent: true or address, plus a Compose app with data
// and no placement. kedgr config validate refuses it with the cluster rules.
func TestConfigValidateRefusesV210MultiServerManifest(t *testing.T) {
	v210 := `project: demo
network: demo
servers:
  a:
    ssh: ops@10.0.0.5
  b:
    ssh: ops@10.0.0.6
apps:
  db:
    kind: compose
    file: db.yml
`
	dir := writeAliasDir(t, v210)
	dbYML := "services:\n  db:\n    image: postgres:16\n    networks: [env]\nvolumes:\n  data: {}\nnetworks:\n  env:\n    external: true\n    name: ${KEDGR_NETWORK}\n"
	if err := os.WriteFile(filepath.Join(dir, "db.yml"), []byte(dbYML), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	code := Run([]string{"config", "validate", "-e", "dev", "--manifest-dir", dir}, &out, &errs)
	if code != 1 || out.Len() != 0 {
		t.Fatalf("v2.1.0 manifest: exit %d, stdout %q, stderr %q; want exit 1", code, out.String(), errs.String())
	}
	for _, want := range []string{
		"servers.a.address: required in a cluster of several servers",
		"servers.b.address: required in a cluster of several servers",
		"servers: exactly one server sets agent: true in a cluster of several servers",
		"apps.db.placement: an app with data must name its server in a cluster of several servers",
	} {
		if !strings.Contains(errs.String(), want) {
			t.Errorf("stderr %q missing %q", errs.String(), want)
		}
	}
}
