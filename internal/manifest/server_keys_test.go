package manifest

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestServerKeysValidate(t *testing.T) {
	const (
		oneAgent = "exactly one server sets agent: true in a cluster of several servers"
		needAddr = "required in a cluster of several servers"
		agentMgr = "the agent's server is always a manager"
		reserved = "label keys starting with kedgr. are reserved"
		badKey   = "invalid label key"
		badValue = `invalid label value: use 1 to 128 letters, digits or :-_.*()?+[]\^$|/`
		unquoted = "label values are strings; quote it"
	)
	manifestOf := func(servers string) string {
		return "project: demo\nnetwork: demo\nservers:\n" + servers +
			"apps:\n  api:\n    kind: image\n    image: ghcr.io/acme/api\n    roles:\n      web:\n        command: [\"serve\"]\n"
	}
	for _, tc := range []struct {
		name    string
		servers string
		want    []Problem
	}{
		{
			name: "one server without agent or address",
			servers: `  pg:
    ssh: ops@10.0.0.5
`,
		},
		{
			name: "one server with agent address and labels",
			servers: `  pg:
    ssh: ops@10.0.0.5
    address: 10.0.0.5
    agent: true
    labels:
      tier: db
      zone.eu-1: a
`,
		},
		{
			name: "several servers with one agent, extra manager and labels",
			servers: `  pg:
    ssh: ops@10.0.0.5
    address: 10.0.0.5
    agent: true
    labels:
      tier: db
  api1:
    ssh: ops@10.0.0.6
    address: 10.0.0.6
    manager: true
    labels:
      tier: api
      rack: "1"
`,
		},
		{
			name: "several servers with no agent",
			servers: `  a:
    ssh: ops@10.0.0.5
    address: 10.0.0.5
  b:
    ssh: ops@10.0.0.6
    address: 10.0.0.6
`,
			want: []Problem{{Path: "servers", Message: "servers: " + oneAgent}},
		},
		{
			name: "several servers with two agents",
			servers: `  a:
    ssh: ops@10.0.0.5
    address: 10.0.0.5
    agent: true
  b:
    ssh: ops@10.0.0.6
    address: 10.0.0.6
    agent: true
`,
			want: []Problem{{Path: "servers", Message: "servers: " + oneAgent}},
		},
		{
			name: "several servers missing one address",
			servers: `  a:
    ssh: ops@10.0.0.5
    address: 10.0.0.5
    agent: true
  b:
    ssh: ops@10.0.0.6
`,
			want: []Problem{{Path: "servers.b.address", Message: "servers.b.address: " + needAddr}},
		},
		{
			name: "several servers missing both addresses",
			servers: `  a:
    ssh: ops@10.0.0.5
    agent: true
  b:
    ssh: ops@10.0.0.6
`,
			want: []Problem{
				{Path: "servers.a.address", Message: "servers.a.address: " + needAddr},
				{Path: "servers.b.address", Message: "servers.b.address: " + needAddr},
			},
		},
		{
			name: "agent and manager on the same server",
			servers: `  pg:
    ssh: ops@10.0.0.5
    address: 10.0.0.5
    agent: true
    manager: true
`,
			want: []Problem{{Path: "servers.pg.manager", Message: "servers.pg.manager: " + agentMgr}},
		},
		{
			name: "agent and manager among several servers",
			servers: `  pg:
    ssh: ops@10.0.0.5
    address: 10.0.0.5
    agent: true
    manager: true
  api1:
    ssh: ops@10.0.0.6
    address: 10.0.0.6
`,
			want: []Problem{{Path: "servers.pg.manager", Message: "servers.pg.manager: " + agentMgr}},
		},
		{
			name: "reserved kedgr label key",
			servers: `  pg:
    ssh: ops@10.0.0.5
    labels:
      kedgr.server: pg
`,
			want: []Problem{{Path: "servers.pg.labels", Message: "servers.pg.labels: " + reserved}},
		},
		{
			name: "invalid label key",
			servers: `  pg:
    ssh: ops@10.0.0.5
    labels:
      Tier: db
`,
			want: []Problem{{Path: "servers.pg.labels", Message: "servers.pg.labels: " + badKey}},
		},
		{
			name: "empty label value",
			servers: `  pg:
    ssh: ops@10.0.0.5
    labels:
      tier: ""
`,
			want: []Problem{{Path: "servers.pg.labels.tier", Message: "servers.pg.labels.tier: " + badValue}},
		},
		{
			name: "label value with space",
			servers: `  pg:
    ssh: ops@10.0.0.5
    labels:
      tier: a b
`,
			want: []Problem{{Path: "servers.pg.labels.tier", Message: "servers.pg.labels.tier: " + badValue}},
		},
		{
			name: "label value with equals",
			servers: `  pg:
    ssh: ops@10.0.0.5
    labels:
      tier: a=b
`,
			want: []Problem{{Path: "servers.pg.labels.tier", Message: "servers.pg.labels.tier: " + badValue}},
		},
		{
			name:    "label value over 128 characters",
			servers: "  pg:\n    ssh: ops@10.0.0.5\n    labels:\n      tier: " + strings.Repeat("v", 129) + "\n",
			want:    []Problem{{Path: "servers.pg.labels.tier", Message: "servers.pg.labels.tier: " + badValue}},
		},
		{
			name: "unquoted numeric label value",
			servers: `  pg:
    ssh: ops@10.0.0.5
    labels:
      rack: 1
`,
			want: []Problem{{Path: "servers.pg.labels.rack", Message: "servers.pg.labels.rack: " + unquoted}},
		},
		{
			name: "unquoted boolean label value",
			servers: `  pg:
    ssh: ops@10.0.0.5
    labels:
      gpu: true
`,
			want: []Problem{{Path: "servers.pg.labels.gpu", Message: "servers.pg.labels.gpu: " + unquoted}},
		},
		{
			name: "sequence label value",
			servers: `  pg:
    ssh: ops@10.0.0.5
    labels:
      zone: [a, b]
`,
			want: []Problem{{Path: "servers.pg.labels.zone", Message: "servers.pg.labels.zone: " + unquoted}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := decodeDoc(yamlDoc(t, manifestOf(tc.servers)))
			if len(tc.want) == 0 {
				if err != nil {
					t.Fatalf("manifest refused: %v", err)
				}
				if tc.name == "several servers with one agent, extra manager and labels" {
					if !m.Servers["pg"].Agent || m.Servers["pg"].Manager || !maps.Equal(m.Servers["pg"].Labels, map[string]string{"tier": "db"}) {
						t.Errorf("pg = %+v", m.Servers["pg"])
					}
					if m.Servers["api1"].Agent || !m.Servers["api1"].Manager || !maps.Equal(m.Servers["api1"].Labels, map[string]string{"tier": "api", "rack": "1"}) {
						t.Errorf("api1 = %+v", m.Servers["api1"])
					}
				}
				return
			}
			var ps Problems
			if !errors.As(err, &ps) {
				t.Fatalf("err = %v, want %#v", err, tc.want)
			}
			if !slices.Equal(ps, tc.want) {
				t.Errorf("problems = %#v, want %#v", ps, tc.want)
			}
		})
	}

	// Stored releases (DecodeRelease and ValidateStored) skip the submitted-only multi-server cluster rules
	// (address required on every server, one agent, and data placement rules), while submitted manifests
	// (DecodeJSON and Load, which config validate uses) refuse them.
	t.Run("stored release exempt from multi-server rules", func(t *testing.T) {
		legacyYAML := "project: demo\nnetwork: demo\nservers:\n  a:\n    ssh: ops@10.0.0.5\n  b:\n    ssh: ops@10.0.0.6\n" +
			"apps:\n  db:\n    kind: compose\n    file: db.yml\n"
		legacyJSON, err := json.Marshal(yamlDoc(t, legacyYAML))
		if err != nil {
			t.Fatal(err)
		}
		want := []Problem{
			{Path: "servers.a.address", Message: "servers.a.address: " + needAddr},
			{Path: "servers.b.address", Message: "servers.b.address: " + needAddr},
			{Path: "servers", Message: "servers: " + oneAgent},
			{Path: "apps.db.placement", Message: "apps.db.placement: an app with data must name its server in a cluster of several servers"},
		}
		_, err = DecodeJSON(legacyJSON)
		var ps Problems
		if !errors.As(err, &ps) || !slices.Equal(ps, want) {
			t.Fatalf("DecodeJSON: %v, want %#v", err, want)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "kedgr.yml"), []byte(legacyYAML), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = Load(dir, "prod")
		ps = nil
		if !errors.As(err, &ps) || len(ps) != len(want) {
			t.Fatalf("Load: %v, want %d problems", err, len(want))
		}
		for i, w := range want {
			if ps[i].Path != w.Path || ps[i].Message != w.Message {
				t.Errorf("Load problem %d = %+v, want %+v", i, ps[i], w)
			}
		}
		m, err := DecodeRelease(legacyJSON, false)
		if err != nil {
			t.Fatalf("DecodeRelease refused a stored release: %v", err)
		}
		if err := m.ValidateStored(); err != nil {
			t.Fatalf("ValidateStored refused a stored release: %v", err)
		}
	})
}

// A v2.1.0-shaped manifest lists several servers without agent: true or address, plus a Compose app with data
// and no placement (and image apps with conflicting or unpinned volumes). Two or more servers always form one
// cluster, so submitted manifests (DecodeJSON and Load) refuse it, while DecodeRelease still decodes a stored release.
func TestV210MultiServerManifestIsRefused(t *testing.T) {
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
  api:
    kind: image
    image: ghcr.io/acme/api
    roles:
      web:
        command: ["serve"]
        volumes: ["data:/data"]
        placement:
          server: a
      worker:
        command: ["work"]
        volumes: ["data:/data"]
        placement:
          server: b
  plain:
    kind: image
    image: ghcr.io/acme/plain
    roles:
      main:
        command: ["run"]
        volumes: ["uploads:/uploads"]
`
	want := []Problem{
		{Path: "servers.a.address", Message: "servers.a.address: required in a cluster of several servers"},
		{Path: "servers.b.address", Message: "servers.b.address: required in a cluster of several servers"},
		{Path: "servers", Message: "servers: exactly one server sets agent: true in a cluster of several servers"},
		{Path: "apps.db.placement", Message: "apps.db.placement: an app with data must name its server in a cluster of several servers"},
		{Path: "apps.plain.roles.main.placement", Message: "apps.plain.roles.main.placement: an app with data must name its server in a cluster of several servers"},
		{Path: "apps.api.roles.worker.placement", Message: "apps.api.roles.worker.placement: volume data is also mounted by apps.api.roles.web, which is placed elsewhere"},
	}
	raw, err := json.Marshal(yamlDoc(t, v210))
	if err != nil {
		t.Fatal(err)
	}
	_, err = DecodeJSON(raw)
	var ps Problems
	if !errors.As(err, &ps) || !slices.Equal(ps, want) {
		t.Fatalf("DecodeJSON: %v, want %#v", err, want)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kedgr.yml"), []byte(v210), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Load(dir, "prod")
	ps = nil
	if !errors.As(err, &ps) || len(ps) != len(want) {
		t.Fatalf("Load: %v, want %d problems", err, len(want))
	}
	for i, w := range want {
		if ps[i].Path != w.Path || ps[i].Message != w.Message {
			t.Errorf("Load problem %d = %+v, want %+v", i, ps[i], w)
		}
	}
	if _, err := DecodeRelease(raw, false); err != nil {
		t.Fatalf("DecodeRelease refused a stored v2.1.0 release: %v", err)
	}
}
