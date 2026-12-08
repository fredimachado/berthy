package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/manifest"
)

func TestReadinessPlanNoteIsStable(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    manifest.Manifest
		note string
	}{
		{"explicit timeout", readyManifest(true, nil), "role web: readiness GET /healthz wants 200 within 5s"},
		{"budget shorter than the default", readyManifest(false, func(a *manifest.App) {
			a.Deploy.DeployTimeout = "10s"
			r := a.Roles["web"]
			r.Readiness = &manifest.Readiness{Path: "/healthz"}
			a.Roles["web"] = r
		}), "role web: readiness GET /healthz wants 200 within 10s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t)
			r := &fakeReacher{}
			engine1 := &boundFake{}
			c := &Controller{Store: s, Engine: engine1, Hosts: hostOf(engine1), Environment: "test", Reacher: r}
			ctx := context.Background()
			actor := Actor{ID: "admin", Admin: true}
			check := func(t *testing.T, req Request) []byte {
				t.Helper()
				plan, err := c.Plan(ctx, actor, req)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(plan.Notes, []string{tc.note}) {
					t.Errorf("notes %q, want %q", plan.Notes, tc.note)
				}
				data, err := json.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			req := Request{DeployRequest: api.DeployRequest{App: "web", Version: digestOfLetter("b"), DryRun: true, Manifest: tc.m}}
			t.Run("first deploy", func(t *testing.T) {
				if first, again := check(t, req), check(t, req); !bytes.Equal(first, again) {
					t.Fatalf("plan changed from %s to %s", first, again)
				}
			})
			seedUptimeRelease(t, s, tc.m)
			predecessor, err := s.Applied(ctx, "web")
			if err != nil {
				t.Fatal(err)
			}
			t.Run("update", func(t *testing.T) {
				if first, again := check(t, req), check(t, req); !bytes.Equal(first, again) {
					t.Fatalf("plan changed from %s to %s", first, again)
				}
			})
			t.Run("rollback", func(t *testing.T) {
				check(t, Request{DeployRequest: api.DeployRequest{App: "web", Kind: "rollback", TargetRelease: predecessor.ID, DryRun: true}})
			})
			if len(r.calls) != 0 {
				t.Fatalf("a plan asked the role: %q", r.calls)
			}
		})
	}
}

func TestReleaseDiffShowsReadiness(t *testing.T) {
	at := func(path string) manifest.Manifest {
		return readyManifest(false, func(a *manifest.App) {
			r := a.Roles["web"]
			r.Readiness = &manifest.Readiness{Path: path}
			a.Roles["web"] = r
		})
	}
	status := 204
	tuned := readyManifest(false, func(a *manifest.App) {
		r := a.Roles["web"]
		r.Readiness = &manifest.Readiness{Path: "/a", Status: &status, Timeout: "10s"}
		a.Roles["web"] = r
	})
	none := readyManifest(false, nil)
	for _, tc := range []struct {
		name     string
		from, to manifest.Manifest
		want     []string
	}{
		{"path", at("/a"), at("/b"), []string{"readiness.path /a -> /b"}},
		{"added", none, at("/healthz"), []string{"readiness.path none -> /healthz"}},
		{"removed", at("/healthz"), none, []string{"readiness.path /healthz -> none"}},
		{"status and timeout", at("/a"), tuned, []string{"readiness.status none -> 204", "readiness.timeout none -> 10s"}},
		{name: "unchanged", from: at("/a"), to: at("/a")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diff := ReleaseDiff("web", &ReleaseSide{Manifest: tc.from}, &ReleaseSide{Manifest: tc.to})
			var changes []string
			for _, c := range diff.Changes {
				if strings.HasPrefix(c.Change, "readiness.") {
					changes = append(changes, c.Change)
					if c.Area != "web" {
						t.Errorf("area %q for %q", c.Area, c.Change)
					}
				}
			}
			if !slices.Equal(changes, tc.want) || diff.Same != (len(tc.want) == 0) {
				t.Fatalf("diff %+v, want readiness changes %q", diff, tc.want)
			}
		})
	}
}
