package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/manifest"
)

func TestDeployProjectMismatchWire(t *testing.T) {
	for _, mode := range []struct {
		name string
		dry  bool
	}{{"preview", true}, {"admission", false}} {
		for _, tc := range []struct {
			name, project, token, message string
			collision                     bool
		}{
			{"malformed", "bad/project-marker", apDeployToken, "invalid manifest project", false},
			{"malformed-agent-token", "bad/project-marker", apAgentDeploy, "operation unavailable or invalid", false},
			{"malformed-compose-collision", "bad/project-marker", apDeployToken, "invalid manifest project", true},
			{"valid", "other", apDeployToken, "environment lab runs project demo; this manifest is for project other", false},
			{"valid-compose-collision", "other", apDeployToken, "Compose project other-lab-derived is shared by apps derived and overridden", true},
		} {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				f := newApprovalFixture(t, false, nil)
				engine1 := gateEngine{}
				f.ctrl.Engine = engine1
				f.ctrl.Hosts = hostOf(engine1)
				t.Cleanup(func() {
					if err := f.ctrl.Drain(context.Background()); err != nil {
						t.Error(err)
					}
				})
				m, err := manifest.DecodeJSON([]byte(apManifestSource))
				if err != nil {
					t.Fatal(err)
				}
				m.Project = tc.project
				if tc.collision {
					m.Apps["derived"] = manifest.App{Kind: "compose", File: "derived.yml"}
					m.Apps["overridden"] = manifest.App{Kind: "compose", File: "overridden.yml", ProjectName: tc.project + "-lab-derived"}
				}
				raw := mustJSON(t, api.DeployRequest{App: "api", Version: apDigest, RequestID: mode.name + "-" + tc.name, Manifest: *m, DryRun: mode.dry})
				w := f.call("POST", "/deploys", tc.token, string(raw))
				want := "{\"code\":\"operation_failed\",\"message\":\"" + tc.message + "\"}\n"
				if w.Code != http.StatusBadRequest || w.Body.String() != want || strings.Contains(w.Body.String(), "project-marker") {
					t.Fatalf("got %d %q, want 400 %q without the marker", w.Code, w.Body.String(), want)
				}
			})
		}
	}
}

func TestFullDeployRequestWire(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "api", "testdata", "deploy-requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var requests map[string]json.RawMessage
	if err := json.Unmarshal(raw, &requests); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(filepath.Join("..", "api", "testdata", "deploy-previews.json"))
	if err != nil {
		t.Fatal(err)
	}
	var previews map[string]string
	if err := json.Unmarshal(raw, &previews); err != nil {
		t.Fatal(err)
	}
	rows := gateRows(t, false)
	for _, kind := range []string{"deploy", "rollback", "restart", "scale", "exec", "run", "prune", "remove", "destroy", "ingress apply"} {
		t.Run(kind, func(t *testing.T) {
			row := rows[kind]
			f := row.fixture(t)
			row.setup(f)
			path := strings.TrimPrefix(row.path, "/")
			w := f.call(row.method, row.path, apAdminToken, string(requests[path]))
			if want := previews[path]; w.Code != http.StatusOK || w.Body.String() != want {
				t.Fatalf("got %d %q, want 200 %q", w.Code, w.Body.String(), want)
			}
		})
	}
}
