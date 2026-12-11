package state

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestSummarizeAppliedPlacement(t *testing.T) {
	cases := []struct {
		name     string
		app      string
		manifest string
		wantData bool
		wantPin  bool
		wantSrvs []string
	}{
		{
			name:     "compose anywhere is unpinned data",
			app:      "db",
			manifest: `{"project":"shop","network":"shop","apps":{"db":{"kind":"compose","file":"compose.yml"}}}`,
			wantData: true,
			wantPin:  false,
		},
		{
			name:     "compose on server is pinned data",
			app:      "db",
			manifest: `{"project":"shop","network":"shop","servers":{"pg":{"ssh":"ops@pg","address":"10.0.0.1","agent":true}},"apps":{"db":{"kind":"compose","file":"compose.yml","placement":{"server":"pg"}}}}`,
			wantData: true,
			wantPin:  true,
			wantSrvs: []string{"pg"},
		},
		{
			name:     "image volume on labels is unpinned data",
			app:      "api",
			manifest: `{"project":"shop","network":"shop","apps":{"api":{"kind":"image","image":"ghcr.io/x/api","placement":{"labels":{"tier":"api"}},"roles":{"web":{"replicas":1,"volumes":["data:/data"]}}}}}`,
			wantData: true,
			wantPin:  false,
		},
		{
			name:     "image volume anywhere is unpinned data",
			app:      "api",
			manifest: `{"project":"shop","network":"shop","apps":{"api":{"kind":"image","image":"ghcr.io/x/api","roles":{"web":{"replicas":1,"volumes":["data:/data"]}}}}}`,
			wantData: true,
			wantPin:  false,
		},
		{
			name:     "image volume on server is pinned data",
			app:      "api",
			manifest: `{"project":"shop","network":"shop","servers":{"pg":{"ssh":"ops@pg","address":"10.0.0.1","agent":true}},"apps":{"api":{"kind":"image","image":"ghcr.io/x/api","roles":{"web":{"replicas":1,"volumes":["data:/data"],"placement":{"server":"pg"}}}}}}`,
			wantData: true,
			wantPin:  true,
			wantSrvs: []string{"pg"},
		},
		{
			name:     "image mixed roles fails when one volume role is unpinned",
			app:      "api",
			manifest: `{"project":"shop","network":"shop","servers":{"pg":{"ssh":"ops@pg","address":"10.0.0.1","agent":true}},"apps":{"api":{"kind":"image","image":"ghcr.io/x/api","roles":{"a":{"replicas":1,"volumes":["data:/data"],"placement":{"server":"pg"}},"b":{"replicas":1,"volumes":["cache:/cache"],"placement":{"labels":{"tier":"api"}}}}}}}`,
			wantData: true,
			wantPin:  false,
			wantSrvs: []string{"pg"},
		},
		{
			name:     "stateless image anywhere has no data",
			app:      "web",
			manifest: `{"project":"shop","network":"shop","apps":{"web":{"kind":"image","image":"ghcr.io/x/web","roles":{"web":{"replicas":2}}}}}`,
			wantData: false,
			wantPin:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := summarizeAppliedPlacement(tc.app, []byte(tc.manifest))
			if err != nil {
				t.Fatalf("summarizeAppliedPlacement: %v", err)
			}
			if got.App != tc.app || got.HasData != tc.wantData || got.Pinned != tc.wantPin || !slices.Equal(got.Servers, tc.wantSrvs) {
				t.Fatalf("got %+v, want data=%v pinned=%v servers=%v", got, tc.wantData, tc.wantPin, tc.wantSrvs)
			}
		})
	}

	t.Run("roles data servers uptime and connector placement", func(t *testing.T) {
		raw := `{"project":"shop","network":"shop","servers":{"pg":{"ssh":"ops@pg","address":"10.0.0.1","agent":true},"api1":{"ssh":"ops@api1","address":"10.0.0.2"}},"apps":{"api":{"kind":"image","image":"ghcr.io/x/api","roles":{"data":{"replicas":1,"volumes":["d:/data"],"placement":{"server":"pg"}},"web":{"replicas":2,"placement":{"labels":{"tier":"api"}},"health":{"uptime":"15s"}},"pin":{"replicas":1,"placement":{"server":"api1"}}}}}}`
		got, err := summarizeAppliedPlacement("api", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if got.Kind != "image" || !got.HasData || !got.Pinned {
			t.Fatalf("got %+v", got)
		}
		if !slices.Equal(got.Servers, []string{"api1", "pg"}) || !slices.Equal(got.DataServers, []string{"pg"}) {
			t.Fatalf("servers=%v dataServers=%v", got.Servers, got.DataServers)
		}
		wantRoles := []AppliedRolePlacement{
			{Role: "data", HasData: true, Server: "pg"},
			{Role: "pin", Server: "api1"},
			{Role: "web", Labels: map[string]string{"tier": "api"}, Uptime: 15 * time.Second},
		}
		if !reflect.DeepEqual(got.Roles, wantRoles) {
			t.Fatalf("roles = %+v, want %+v", got.Roles, wantRoles)
		}

		connRaw := `{"project":"shop","network":"shop","ingress":{"cloudflare":{"account_id":"a","api_token_secret":"t","image":"cloudflare/cloudflared@sha256:1111111111111111111111111111111111111111111111111111111111111111","placement":{"every_server":true,"labels":{"tier":"api"}}}},"apps":{"ingress":{"kind":"image","image":"cloudflare/cloudflared","roles":{"cloudflared":{"replicas":1}}}}}`
		conn, err := summarizeAppliedPlacement("ingress", []byte(connRaw))
		if err != nil {
			t.Fatal(err)
		}
		wantConn := []AppliedRolePlacement{{Role: "cloudflared", EveryServer: true, Labels: map[string]string{"tier": "api"}}}
		if !reflect.DeepEqual(conn.Roles, wantConn) {
			t.Fatalf("connector roles = %+v, want %+v", conn.Roles, wantConn)
		}
	})
}
