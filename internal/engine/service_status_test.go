package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// InspectService fetches ServiceStatus via GET /services?status=true for global services (even with constraints Kedgr
// does not parse), leaves ServiceStatus nil when Docker omits it, and makes no extra list call for replicated services.
func TestInspectServiceFetchesStatusForGlobalServices(t *testing.T) {
	ctx := context.Background()
	var listCalls int
	var gotStatusParam, gotFilters string
	var listBody string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.44/services/global-1":
			_, _ = w.Write([]byte(`{"ID":"global-1","Version":{"Index":7},"Spec":{"Name":"demo-test-ingress-connector","Mode":{"Global":{}},"TaskTemplate":{"Placement":{"Constraints":["node.platform.os==linux"]}}}}`))
		case "/v1.44/services/repl-1":
			_, _ = w.Write([]byte(`{"ID":"repl-1","Version":{"Index":3},"Spec":{"Name":"demo-test-api-web","Mode":{"Replicated":{"Replicas":2}}}}`))
		case "/v1.44/services":
			listCalls++
			gotStatusParam = r.URL.Query().Get("status")
			gotFilters = r.URL.Query().Get("filters")
			_, _ = w.Write([]byte(listBody))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	e := testEngine(&http.Client{Transport: rewriteTransport{base: srv.URL}})

	// Global service with ServiceStatus present in /services?status=true.
	listBody = `[{"ID":"global-1","ServiceStatus":{"RunningTasks":2,"DesiredTasks":2,"CompletedTasks":0}}]`
	snap, err := e.Cluster().InspectService(ctx, "global-1")
	if err != nil {
		t.Fatalf("InspectService(global-1): %v", err)
	}
	if listCalls != 1 || gotStatusParam != "true" {
		t.Fatalf("list calls=%d status=%q, want 1 and true", listCalls, gotStatusParam)
	}
	var filters map[string][]string
	if err := json.Unmarshal([]byte(gotFilters), &filters); err != nil || len(filters["id"]) != 1 || filters["id"][0] != "global-1" {
		t.Fatalf("filters=%q, want id=[global-1]", gotFilters)
	}
	if snap.ServiceStatus == nil || snap.ServiceStatus.DesiredTasks != 2 || snap.ServiceStatus.RunningTasks != 2 {
		t.Fatalf("ServiceStatus = %+v, want DesiredTasks=2 RunningTasks=2", snap.ServiceStatus)
	}

	// Global service when Docker omits ServiceStatus: remains nil, never 0 or 1.
	listBody = `[{"ID":"global-1"}]`
	snap, err = e.Cluster().InspectService(ctx, "global-1")
	if err != nil {
		t.Fatalf("InspectService(global-1 missing status): %v", err)
	}
	if snap.ServiceStatus != nil {
		t.Fatalf("ServiceStatus = %+v, want nil when omitted", snap.ServiceStatus)
	}

	// Replicated service does not call /services.
	before := listCalls
	snap, err = e.Cluster().InspectService(ctx, "repl-1")
	if err != nil {
		t.Fatalf("InspectService(repl-1): %v", err)
	}
	if listCalls != before {
		t.Fatalf("replicated InspectService made %d extra /services calls", listCalls-before)
	}
}

// SwarmApps passes status=true to GET /services and populates Role.Desired for global services from
// ServiceStatus.DesiredTasks so kedgr ps displays 2/2 instead of 2/?.
func TestSwarmAppsReadsGlobalDesiredFromServiceStatus(t *testing.T) {
	ctx := context.Background()
	var gotStatus string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.44/services":
			gotStatus = r.URL.Query().Get("status")
			_, _ = w.Write([]byte(`[{"ID":"conn-1","Spec":{"Name":"demo-test-ingress-connector","Mode":{"Global":{}}},"ServiceStatus":{"RunningTasks":2,"DesiredTasks":2,"CompletedTasks":0}}]`))
		case "/v1.44/tasks":
			_, _ = w.Write([]byte(`[
				{"ID":"t1","ServiceID":"conn-1","NodeID":"n1","DesiredState":"running","Spec":{"ContainerSpec":{"Image":"cloudflare/cloudflared:1"}},"Status":{"State":"running","ContainerStatus":{"ContainerID":"c1"}}},
				{"ID":"t2","ServiceID":"conn-1","NodeID":"n2","DesiredState":"running","Spec":{"ContainerSpec":{"Image":"cloudflare/cloudflared:1"}},"Status":{"State":"running","ContainerStatus":{"ContainerID":"c2"}}}
			]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	e := testEngine(&http.Client{Transport: rewriteTransport{base: srv.URL}})
	apps, _, err := e.Cluster().SwarmApps(ctx)
	if err != nil {
		t.Fatalf("SwarmApps: %v", err)
	}
	if gotStatus != "true" {
		t.Fatalf("GET /services status query = %q, want true", gotStatus)
	}
	if len(apps) != 1 || len(apps[0].Roles) != 1 {
		t.Fatalf("apps = %+v, want 1 app with 1 role", apps)
	}
	role := apps[0].Roles[0]
	if role.Running != 2 || role.Desired == nil || *role.Desired != 2 {
		t.Fatalf("global role = Running:%d Desired:%v, want 2/2", role.Running, role.Desired)
	}
}

// Docker's /services?filters={"id":[...]} matches by ID prefix. InspectService must require
// exactly one entry whose ID equals the requested service ID and return a fixed error otherwise.
func TestInspectServiceRequiresExactSingleStatusMatch(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		listBody string
	}{
		{
			name:     "prefix collision",
			listBody: `[{"ID":"global-1","ServiceStatus":{"RunningTasks":2,"DesiredTasks":2}},{"ID":"global-10","ServiceStatus":{"RunningTasks":5,"DesiredTasks":5}}]`,
		},
		{
			name:     "wrong id",
			listBody: `[{"ID":"global-10","ServiceStatus":{"RunningTasks":5,"DesiredTasks":5}}]`,
		},
		{
			name:     "empty list",
			listBody: `[]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1.44/services/global-1":
					_, _ = w.Write([]byte(`{"ID":"global-1","Version":{"Index":7},"Spec":{"Name":"demo-test-ingress-connector","Mode":{"Global":{}}}}`))
				case "/v1.44/services":
					_, _ = w.Write([]byte(tc.listBody))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			e := testEngine(&http.Client{Transport: rewriteTransport{base: srv.URL}})
			_, err := e.Cluster().InspectService(ctx, "global-1")
			if !errors.Is(err, ErrServiceStatusUnavailable) || err.Error() != "service status unavailable" {
				t.Fatalf("InspectService(%s) err = %v, want %v", tc.name, err, ErrServiceStatusUnavailable)
			}
		})
	}
}
