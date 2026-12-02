package agentclient

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"
)

const (
	demoStatusPrefix = "/p/v1/projects/demo/environments/prod/"
	shopStatusPrefix = "/p/v1/projects/shop/environments/prod/"
	demoStatusAgent  = `{"project":"demo","environment":"prod"}`
	shopStatusAgent  = `{"project":"shop","environment":"prod"}`
	statusWebApp     = `[{"ref":{"kind":"image","name":"web"}}]`
	statusWebDeploy  = `{"id":"op2","kind":"deploy","app":"web","state":"rolled_back"}`
)

func TestReadContextStatusUsesEachTargetsOwnScopeAndBearer(t *testing.T) {
	server, calls := statusServer(t, map[string]statusReply{
		shopStatusPrefix + "agent":          {body: shopStatusAgent},
		shopStatusPrefix + "apps":           {body: statusWebApp},
		shopStatusPrefix + "audit":          {body: `[{"operation_id":"op2"}]`},
		shopStatusPrefix + "operations/op2": {body: statusWebDeploy},
		demoStatusPrefix + "apps":           {body: statusWebApp},
		demoStatusPrefix + "audit":          {body: `[{"operation_id":"op2"}]`},
		demoStatusPrefix + "operations/op2": {body: `{"id":"op2","kind":"deploy","app":"web","state":"succeeded"}`},
	})
	for _, tc := range []struct {
		project, prefix, state string
	}{
		{"demo", demoStatusPrefix, "succeeded"},
		{"shop", shopStatusPrefix, "rolled_back"},
	} {
		target := statusTarget(t, server, tc.project, tc.prefix)
		before := len(calls())
		got, err := ReadContextStatus(t.Context(), server.Client(), target)
		var want []string
		for _, endpoint := range []string{"agent", "apps", "audit", "operations/op2"} {
			want = append(want, tc.prefix+endpoint+" Bearer "+tc.project+"-token")
		}
		if actual := calls()[before:]; !slices.Equal(actual, want) {
			t.Errorf("%s requests = %v, want %v", tc.project, actual, want)
		}
		if err != nil || got.AppsErr != nil || len(got.Apps) != 1 || got.Apps[0].Ref.Name != "web" ||
			got.OperationErr != nil || got.Operation == nil || got.Operation.State != tc.state {
			t.Errorf("%s status = %+v, error = %v", tc.project, got, err)
		}
	}
}

func TestReadContextStatusResolvesTheNewestAuditedOperation(t *testing.T) {
	server, calls := statusServer(t, map[string]statusReply{
		demoStatusPrefix + "audit":          {body: `[{"operation_id":"","action":"token_create:x"},{"operation_id":"op2"},{"operation_id":"op1"}]`},
		demoStatusPrefix + "operations/op2": {body: statusWebDeploy},
		demoStatusPrefix + "operations/op1": {body: `{"id":"op1","state":"succeeded"}`},
	})
	got, err := ReadContextStatus(t.Context(), server.Client(), statusTarget(t, server, "demo", demoStatusPrefix))
	if err != nil || got.OperationErr != nil || got.Operation == nil || got.Operation.ID != "op2" || got.Operation.State != "rolled_back" {
		t.Errorf("operation = %+v, operation error = %v, identity error = %v", got.Operation, got.OperationErr, err)
	}
	requests := calls()
	if len(requests) != 4 || requests[3] != demoStatusPrefix+"operations/op2 Bearer demo-token" {
		t.Errorf("requests = %v, want only op2 read after agent, apps and audit", requests)
	}
}

func TestReadContextStatusTellsEmptyHistoryFromUnknown(t *testing.T) {
	for _, tc := range []struct {
		name, audit string
		wantErr     error
	}{
		{"empty", `[]`, nil},
		{"no operation in the window", `[{"action":"token_create:x"}]`, ErrLastOperationUnknown},
		{"null", `null`, ErrInvalidResponse},
		{"object", `{}`, ErrInvalidResponse},
		{"operation missing", `[{"operation_id":"missing"}]`, &HTTPStatusError{Status: http.StatusNotFound}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := statusServer(t, map[string]statusReply{demoStatusPrefix + "audit": {body: tc.audit}})
			got, err := ReadContextStatus(t.Context(), server.Client(), statusTarget(t, server, "demo", demoStatusPrefix))
			if err != nil || got.Operation != nil || !reflect.DeepEqual(got.OperationErr, tc.wantErr) {
				t.Errorf("operation = %+v, operation error = %v, identity error = %v; want operation error %v", got.Operation, got.OperationErr, err, tc.wantErr)
			}
		})
	}
}

func TestReadContextStatusKeepsOtherFactsWhenOneReadFails(t *testing.T) {
	for _, tc := range []struct {
		name    string
		apps    statusReply
		wantErr error
	}{
		{"HTTP failure", statusReply{code: http.StatusInternalServerError}, &HTTPStatusError{Status: http.StatusInternalServerError}},
		{"null", statusReply{body: `null`}, ErrInvalidResponse},
		{"empty", statusReply{body: `[]`}, nil},
		{"incomplete reference", statusReply{body: `[{"ref":{"kind":"","name":"x"}}]`}, ErrInvalidResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := statusServer(t, map[string]statusReply{
				demoStatusPrefix + "apps":           tc.apps,
				demoStatusPrefix + "audit":          {body: `[{"operation_id":"op2"}]`},
				demoStatusPrefix + "operations/op2": {body: statusWebDeploy},
			})
			got, err := ReadContextStatus(t.Context(), server.Client(), statusTarget(t, server, "demo", demoStatusPrefix))
			if err != nil || got.OperationErr != nil || got.Operation == nil || got.Operation.ID != "op2" {
				t.Errorf("operation = %+v, operation error = %v, identity error = %v", got.Operation, got.OperationErr, err)
			}
			if !reflect.DeepEqual(got.AppsErr, tc.wantErr) {
				t.Errorf("apps error = %v, want %v", got.AppsErr, tc.wantErr)
			}
			if tc.wantErr == nil && (got.Apps == nil || len(got.Apps) != 0) {
				t.Errorf("apps = %#v, want a non-nil empty slice", got.Apps)
			}
		})
	}
	t.Run("wrong identity", func(t *testing.T) {
		server, calls := statusServer(t, map[string]statusReply{demoStatusPrefix + "agent": {body: shopStatusAgent}})
		_, err := ReadContextStatus(t.Context(), server.Client(), statusTarget(t, server, "demo", demoStatusPrefix))
		if !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("identity error = %v, want %v", err, ErrInvalidResponse)
		}
		if got := calls(); !slices.Equal(got, []string{demoStatusPrefix + "agent Bearer demo-token"}) {
			t.Errorf("requests = %v, want only the identity check", got)
		}
	})
}

type statusReply struct {
	code int
	body string
}

func statusServer(t *testing.T, replies map[string]statusReply) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		mu.Lock()
		calls = append(calls, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		reply, ok := replies[r.URL.Path]
		if !ok {
			switch r.URL.Path {
			case demoStatusPrefix + "agent":
				reply.body = demoStatusAgent
			case demoStatusPrefix + "apps", demoStatusPrefix + "audit":
				reply.body = `[]`
			default:
				reply.code = http.StatusNotFound
			}
		}
		if reply.code != 0 {
			w.WriteHeader(reply.code)
		}
		fmt.Fprint(w, reply.body)
	}))
	t.Cleanup(server.Close)
	return server, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

func statusTarget(t *testing.T, server *httptest.Server, project, prefix string) *Target {
	t.Helper()
	base, err := ParseAgentURL(server.URL + "/p")
	if err != nil {
		t.Fatal(err)
	}
	return &Target{Project: project, Env: "prod", Base: base, Prefix: prefix, Token: project + "-token"}
}
