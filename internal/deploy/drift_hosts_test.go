package deploy

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"kedgr/internal/api"
)

// Drift reads the release image on a server that may run it. A drained agent with a cold cache never ran a task of an
// Anywhere release, so drift reads an eligible server first, and a server that lacks the image hands the read on to the
// next (r1 F2): the worker b that holds the image answers, and drift reports no "release image unavailable". A drained
// agent is not read before an eligible server.
func TestDriftReadsTheImageWhereATaskCouldRun(t *testing.T) {
	c, e, hs := pullCluster(t)
	if op := runBound(t, c.Store, c, Request{DeployRequest: api.DeployRequest{RequestID: "drift", App: "web", Version: "sha256:" + strings.Repeat("b", 64), Manifest: placedManifest(nil, false)}}); op.State != "succeeded" {
		t.Fatalf("deploy %s %q", op.State, op.Err)
	}
	for _, tc := range []struct {
		name    string
		drained bool
	}{{"a drained", true}, {"a active", false}} {
		t.Run(tc.name, func(t *testing.T) {
			e.nodes[0].Availability = "active"
			if tc.drained {
				e.nodes[0].Availability = "drain"
			}
			hs.mu.Lock()
			hs.held = map[string]bool{"b": true, "c": true}
			hs.reads = nil
			hs.mu.Unlock()
			if _, err := c.Drift(context.Background(), "web"); err != nil {
				t.Fatalf("drift: %v, want the image read on b", err)
			}
			// A drained agent is read last: b, eligible, answers first.
			want := []string{"b"}
			if !tc.drained {
				want = []string{"a", "b"}
			}
			hs.mu.Lock()
			defer hs.mu.Unlock()
			if !slices.Equal(hs.reads, want) {
				t.Errorf("image read on %q, want %q", hs.reads, want)
			}
		})
	}
}

// An inspect that answers 200 with {} shows no image: drift reads on, as after a 404 (r2 F7). The active worker b answers
// {}, c lacks the image, and the drained agent a holds it with its HEALTHCHECK, so drift reads b, c and then a, reports
// nothing, and pulls nothing.
func TestDriftReadsPastAnInspectWithNoImageID(t *testing.T) {
	c, e, hs := pullCluster(t)
	// The role sets no health, so the image's HEALTHCHECK is the service's, and an image read without it differs.
	hs.healthcheck = json.RawMessage(`{"Test":["CMD","true"],"Interval":1000000000}`)
	m := placedManifest(nil, false)
	web := m.Apps["web"]
	role := web.Roles["web"]
	role.Health = nil
	web.Roles["web"] = role
	m.Apps["web"] = web
	if op := runBound(t, c.Store, c, Request{DeployRequest: api.DeployRequest{RequestID: "drift", App: "web", Version: "sha256:" + strings.Repeat("b", 64), Manifest: m}}); op.State != "succeeded" {
		t.Fatalf("deploy %s %q", op.State, op.Err)
	}
	e.nodes[0].Availability = "drain"
	hs.mu.Lock()
	hs.held = map[string]bool{"a": true}
	hs.incomplete = map[string]bool{"b": true}
	hs.reads = nil
	hs.mu.Unlock()
	before := len(e.changes())
	report, err := c.Drift(context.Background(), "web")
	if err != nil || len(report.Lines) != 0 {
		t.Fatalf("drift %+v %v, want no drift read on a", report, err)
	}
	hs.mu.Lock()
	defer hs.mu.Unlock()
	if want := []string{"b", "c", "a"}; !slices.Equal(hs.reads, want) {
		t.Errorf("image read on %q, want %q", hs.reads, want)
	}
	if changes := e.changes(); len(changes) != before {
		t.Errorf("drift changed %q", changes[before:])
	}
}
