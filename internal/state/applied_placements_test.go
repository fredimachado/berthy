package state

import (
	"slices"
	"testing"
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
}
