package agent

import (
	"context"
	"errors"
	"testing"

	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

// legacyData declares a cluster of two servers (agent: true on a) with an image role that mounts a volume and a
// Compose app, neither of which names its server.
const legacyData = `{"project":"demo","network":"demo","servers":{"a":{"ssh":"ops@10.0.0.5","address":"10.0.0.5","agent":true},"b":{"ssh":"ops@10.0.0.6","address":"10.0.0.6"}},` +
	`"apps":{"api":{"kind":"image","image":"ghcr.io/acme/api","roles":{"web":{"volumes":["data:/data"]}}},` +
	`"db":{"kind":"compose","file":"db.yml"}}}`

// The data rules apply to a manifest submitted now. A release Kedgr stored before them still decodes, and the running
// manifest, which monitoring, scheduling and the app listings read, still assembles from it.
func TestALegacyReleaseWithDataStaysReadable(t *testing.T) {
	const appData = "an app with data must name its server when the manifest declares a cluster of several servers"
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

// A v2.1.0-shaped manifest lists several candidate servers with no agent: true and no address, plus a Compose app
// with data and no placement. Deploy admission accepts it without applying the cluster rules.
func TestDeployAdmissionAcceptsV210CandidateServers(t *testing.T) {
	body := `{"request_id":"req-v210","app":"api","version":"` + apDigest + `","dry_run":true` +
		`,"manifest":{"project":"demo","network":"overlay","servers":{"a":{"ssh":"ops@10.0.0.5"},"b":{"ssh":"ops@10.0.0.6"}},` +
		`"apps":{"api":{"kind":"image","image":"ghcr.io/acme/api","roles":{"web":{"volumes":["data:/data"]}}},` +
		`"db":{"kind":"compose","file":"db.yml"}}}}`
	f := newApprovalFixture(t, false, nil)
	if w := f.call("POST", "/deploys", apDeployToken, body); w.Code != 200 {
		t.Fatalf("v2.1.0 candidate servers deploy admission = %d %q, want 200", w.Code, w.Body.String())
	}
	f.noOperation()
}
