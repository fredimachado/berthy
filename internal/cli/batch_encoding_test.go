package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"berthy/internal/agentclient"
	"berthy/internal/api"
	"berthy/internal/gitcheck"
	"berthy/internal/manifest"
)

func TestBatchPreflightRejectsUnencodableRequests(t *testing.T) {
	for _, stage := range []string{"lookup", "plan"} {
		t.Run(stage, func(t *testing.T) {
			var lookups, plans atomic.Int32
			digest := "docker.io/library/alpine@sha256:" + strings.Repeat("a", 64)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/agent"):
					fmt.Fprint(w, `{"project":"demo","environment":"dev","protected":true,"effective_protected":true}`)
				case strings.HasSuffix(r.URL.Path, "/images/resolve"):
					lookups.Add(1)
					fmt.Fprintf(w, `{"image":%q,"tag":"stable"}`, digest)
				case strings.HasSuffix(r.URL.Path, "/deploys"):
					plans.Add(1)
					fmt.Fprint(w, `{}`)
				}
			}))
			defer server.Close()
			base, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			good := manifest.Manifest{Protected: true, Apps: map[string]manifest.App{"api": {Kind: "image", Image: "alpine"}}}
			bad := good
			bad.Backups = map[string]manifest.Backup{"bad": {Retention: &manifest.Retention{Keep: make(chan int)}}}
			m, req := good, api.DeployRequest{App: "api", Manifest: good}
			if stage == "lookup" {
				m = bad
			} else {
				req.Manifest = bad
			}
			var out, errs bytes.Buffer
			handled, code := prepareBatchTags(context.Background(), server.Client(), &agentclient.Target{Base: base, Prefix: "/v1/projects/demo/environments/dev/", Project: "demo", Env: "dev"}, commandFlags{dry: true}, &m, gitcheck.Checkout{}, []deployStep{{app: "api", req: req}}, map[string]string{"api": "stable"}, &out, &errs)
			wantLookups := int32(0)
			if stage == "plan" {
				wantLookups = 1
			}
			if !handled || code != 1 || lookups.Load() != wantLookups || plans.Load() != 0 || errs.Len() == 0 {
				t.Fatalf("handled %t code %d lookups %d plans %d stderr %q", handled, code, lookups.Load(), plans.Load(), errs.String())
			}
		})
	}
}
