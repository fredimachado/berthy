package agent

import "testing"

// A placement writes server or labels with a value. A request body that writes either as null is refused while it is
// decoded: the decoder reads the null as an absent key, so {"server":"a","labels":null} would pass as one selector.
func TestAdmissionRefusesANullPlacementSelector(t *testing.T) {
	const invalid = `{"code":"bad_request","message":"invalid request"}` + "\n"
	body := func(placement string, dryRun bool) string {
		return `{"request_id":"req-1","app":"api","version":"` + apDigest + `","dry_run":` + map[bool]string{true: "true", false: "false"}[dryRun] +
			`,"manifest":{"project":"demo","network":"overlay","servers":{"test":{"ssh":"ops@10.0.0.5","address":"10.0.0.5","agent":true},"b":{"ssh":"ops@10.0.0.6","address":"10.0.0.6"}},` +
			`"apps":{"api":{"kind":"image","image":"ghcr.io/acme/api","placement":` + placement + `,"roles":{"web":{}}}}}}`
	}
	for name, placement := range map[string]string{
		"labels null": `{"server":"test","labels":null}`,
		"server null": `{"server":null,"labels":{"tier":"web"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newApprovalFixture(t, false, nil)
			if w := f.call("POST", "/deploys", apDeployToken, body(placement, false)); w.Code != 400 || w.Body.String() != invalid {
				t.Fatalf("answer = %d %q, want 400 invalid request", w.Code, w.Body.String())
			}
			f.noOperation()
		})
	}
	// The same body with a valid placement, the fixture's one server, is read and planned.
	f := newApprovalFixture(t, false, nil)
	if w := f.call("POST", "/deploys", apDeployToken, body(`{"server":"test"}`, true)); w.Code != 200 {
		t.Fatalf("valid placement: %d %q", w.Code, w.Body.String())
	}
	f.noOperation()
}
