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
	if !errors.As(err, &ps) || len(ps) != 2 || ps[0].Message != "apps.api.roles.web.placement: "+appData || ps[1].Message != "apps.db.placement: "+appData {
		t.Fatalf("submitted: %v, want the data problem of api and of db", err)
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
