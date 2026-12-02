package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
)

// deployAllLosingAnswers serves deploy-all from agent, which handles every request; the answer to send n (1 is the first) of an
// app's admission is lost when lose(app, n) says so, as if the connection broke after the agent admitted it.
func deployAllLosingAnswers(t *testing.T, agent *fakeDeployAgent, lose func(app string, n int) bool) {
	t.Helper()
	old := newDeploymentHTTPClient
	t.Cleanup(func() { newDeploymentHTTPClient = old })
	sends := map[string]int{}
	newDeploymentHTTPClient = func() *http.Client {
		return &http.Client{Transport: progressRoundTrip(func(r *http.Request) (*http.Response, error) {
			var body struct {
				App    string `json:"app"`
				DryRun bool   `json:"dry_run"`
			}
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/deploys") {
				b, err := io.ReadAll(r.Body)
				if err != nil || json.Unmarshal(b, &body) != nil {
					return nil, io.ErrUnexpectedEOF
				}
				r.Body = io.NopCloser(bytes.NewReader(b))
			}
			w := httptest.NewRecorder()
			agent.serve(w, r)
			if body.App != "" && !body.DryRun {
				sends[body.App]++
				if lose(body.App, sends[body.App]) {
					return nil, io.ErrUnexpectedEOF
				}
			}
			return w.Result(), nil
		})}
	}
}

// A deploy of every app resends an admission whose answer was lost with the same URL, so a resent run start keeps run=N and a
// resent later admission keeps lease=ID. A run that stops because every send of an app was lost still releases its lease.
func TestDeployAllResendsKeepTheRunQuery(t *testing.T) {
	lease := "lease=" + fakeLease
	for _, tc := range []struct {
		name    string
		lose    func(app string, n int) bool
		code    int
		queries []string
	}{
		{"each first answer lost", func(_ string, n int) bool { return n == 1 }, 0, []string{"run=3", "run=3", lease, lease, lease, lease}},
		{"every redis answer lost", func(app string, _ int) bool { return app == "redis" }, 1, []string{"run=3", lease, lease, lease}},
		// The run never learned its lease, so it cannot release it: the lease ends leaseIdle after its operation ends.
		{"every run start answer lost", func(app string, _ int) bool { return app == "postgres" }, 1, []string{"run=3", "run=3", "run=3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &fakeDeployAgent{leases: true}
			dir, cfg := deployAllFiles(t, allAppsManifest, "http://agent.invalid")
			deployAllLosingAnswers(t, agent, tc.lose)
			synctest.Test(t, func(t *testing.T) {
				code, out, errs := deployAllCommand(t, dir, cfg, "--version", "api=v1.0.2")
				if code != tc.code {
					t.Fatalf("exit %d, want %d: %s\n%s", code, tc.code, errs, out)
				}
				if got := agent.admissionQueries(); strings.Join(got, " ") != strings.Join(tc.queries, " ") {
					t.Fatalf("admission queries %q, want %q", got, tc.queries)
				}
				bodies, after := agent.releaseLog()
				if tc.queries[len(tc.queries)-1] == "run=3" {
					if len(bodies) != 0 {
						t.Fatalf("released %q, a lease the run never learned", bodies)
					}
					return
				}
				if len(bodies) != 1 || bodies[0] != `{"dry_run":false,"message":"","lease":"`+fakeLease+`"}` || after[0] != len(agent.deploys) {
					t.Fatalf("releases %q after %v of %d deploy requests, want one release of the lease after the last", bodies, after, len(agent.deploys))
				}
			})
		})
	}
}
