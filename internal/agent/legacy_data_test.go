package agent

import (
	"context"
	"errors"
	"testing"

	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

// legacyData was a valid manifest before placement: two servers, and an image role that mounts a volume and a Compose app,
// neither of which names its server.
const legacyData = `{"project":"demo","network":"demo","servers":{"a":{"ssh":"ops@10.0.0.5"},"b":{"ssh":"ops@10.0.0.6"}},` +
	`"apps":{"api":{"kind":"image","image":"ghcr.io/acme/api","roles":{"web":{"volumes":["data:/data"]}}},` +
	`"db":{"kind":"compose","file":"db.yml"}}}`

// The data rules apply to a manifest submitted now. A release Kedgr stored before them still decodes, and the running
// manifest, which monitoring, scheduling and the app listings read, still assembles from it.
func TestALegacyReleaseWithDataStaysReadable(t *testing.T) {
	const appData = "an app with data must name its server when the manifest lists several servers"
	_, err := manifest.DecodeJSON([]byte(legacyData))
	var ps manifest.Problems
	want := []string{
		"servers.a.address: required when several servers are listed",
		"servers.b.address: required when several servers are listed",
		"servers: exactly one server sets agent: true when several are listed",
		"apps.api.roles.web.placement: " + appData,
		"apps.db.placement: " + appData,
	}
	if !errors.As(err, &ps) || len(ps) != len(want) {
		t.Fatalf("submitted: %v, want %q", err, want)
	}
	for i, w := range want {
		if ps[i].Message != w {
			t.Fatalf("submitted[%d] = %q, want %q", i, ps[i].Message, w)
		}
	}
	if _, err := manifest.DecodeRelease([]byte(legacyData), false); err != nil {
		t.Fatalf("stored: %v", err)
	}
	s := openIngressStoreWithOpener(t, state.Open)
	recordRelease(t, s, "legacy", legacyData)
	m, err := runningManifest(context.Background(), s)
	if err != nil || len(m.Apps) != 2 || len(m.Servers) != 2 {
		t.Fatalf("running manifest: %d apps, %d servers, %v", len(m.Apps), len(m.Servers), err)
	}
}
