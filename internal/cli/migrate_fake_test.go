package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"kedgr/internal/agentclient"
	"kedgr/internal/api"
)

// fakeMoveAgent is an agent's handoff routes over one environment's move row, with the gate texts and checks the real
// routes apply to what a test exercises. It records each request as "METHOD path" and serves concurrently.
type fakeMoveAgent struct {
	t       *testing.T
	mu      sync.Mutex
	row     api.HandoffStatus // Phase "" is no row
	running map[string]bool   // the app's workload runs
	recon   map[string]string // a handoff start that succeeded and has no done yet
	ops     map[string]api.Operation
	byReq   map[string]string // request id → operation id
	calls   []string
	// failStart makes the named app's handoff starts fail.
	failStart map[string]bool
	// drop makes the next request "METHOD path" fail without an answer, after the route ran when after is set.
	drop      string
	dropAfter bool
	srv       *httptest.Server
}

func newFakeMoveAgent(t *testing.T, row api.HandoffStatus) *fakeMoveAgent {
	f := &fakeMoveAgent{t: t, row: row, running: map[string]bool{}, recon: map[string]string{}, ops: map[string]api.Operation{},
		byReq: map[string]string{}, failStart: map[string]bool{}}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

// agent is a handoffAgent for f with the test token.
func (f *fakeMoveAgent) agent() handoffAgent {
	u, err := url.Parse(f.srv.URL)
	if err != nil {
		f.t.Fatal(err)
	}
	return handoffAgent{c: agentclient.NewHTTPClient(), t: &agentclient.Target{Project: "shop", Env: "dev", Base: u,
		Prefix: "/v1/projects/shop/environments/dev/", Token: "secret-token"}}
}

// addr is the fake's ADDRESS:PORT.
func (f *fakeMoveAgent) addr() string { return strings.TrimPrefix(f.srv.URL, "http://") }

// requests returns the recorded requests, each "METHOD path".
func (f *fakeMoveAgent) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeMoveAgent) app(name string) *api.HandoffAppStatus {
	for i := range f.row.Apps {
		if f.row.Apps[i].Name == name {
			return &f.row.Apps[i]
		}
	}
	return nil
}

func refuse(w http.ResponseWriter, status int, message string) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(api.Error{Code: "conflict", Message: message}) //nolint:errcheck // The client reports a broken answer.
}

func (f *fakeMoveAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/v1/projects/shop/environments/dev/")
	key := r.Method + " " + path
	f.calls = append(f.calls, key)
	if r.Header.Get("Authorization") != "Bearer secret-token" {
		refuse(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	if f.drop == key && !f.dropAfter {
		f.drop = ""
		panic(http.ErrAbortHandler)
	}
	f.serve(w, r, key, body)
	if f.drop == key {
		f.drop = ""
		panic(http.ErrAbortHandler)
	}
}

func (f *fakeMoveAgent) serve(w http.ResponseWriter, r *http.Request, key string, body []byte) {
	var attempt struct {
		Attempt   string `json:"attempt"`
		Operation string `json:"operation"`
		ReleaseID int64  `json:"release_id"`
		RequestID string `json:"request_id"`
	}
	if len(body) != 0 && json.Unmarshal(body, &attempt) != nil {
		refuse(w, http.StatusBadRequest, "invalid request")
		return
	}
	starting := f.row.Phase == "arrived" && f.row.Side == "target" || f.row.Phase == "restoring" && f.row.Side == "source"
	parts := strings.Split(strings.TrimPrefix(key, r.Method+" "), "/")
	switch {
	case key == "GET handoff":
		out := f.row
		out.Apps = append([]api.HandoffAppStatus{}, f.row.Apps...)
		if r.URL.RawQuery == "running=1" && starting {
			for i := range out.Apps {
				out.Apps[i].Running, out.Apps[i].Reconcile = f.running[out.Apps[i].Name], f.recon[out.Apps[i].Name]
			}
		}
		json.NewEncoder(w).Encode(out) //nolint:errcheck // The client reports a broken answer.
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "operations":
		op, ok := f.ops[parts[1]]
		if !ok {
			refuse(w, http.StatusNotFound, "no such operation")
			return
		}
		json.NewEncoder(w).Encode(op) //nolint:errcheck // The client reports a broken answer.
	case r.Method == "POST" && len(parts) == 4 && parts[0] == "handoff" && parts[1] == "apps":
		f.appRoute(w, parts[2], parts[3], attempt.Attempt, attempt.Operation, attempt.ReleaseID, attempt.RequestID, starting)
	default:
		f.t.Errorf("unexpected request %s", key)
		refuse(w, http.StatusNotFound, "not found")
	}
}

func (f *fakeMoveAgent) appRoute(w http.ResponseWriter, name, action, attempt, operation string, release int64, requestID string, starting bool) {
	a := f.app(name)
	switch {
	case attempt != f.row.Attempt:
		refuse(w, http.StatusConflict, "the move here is another one")
		return
	case a == nil:
		refuse(w, http.StatusConflict, "the app is not part of this move")
		return
	case !starting:
		refuse(w, http.StatusConflict, "the move here is not starting")
		return
	}
	switch action {
	case "start":
		if a.Done || release != a.Target {
			refuse(w, http.StatusConflict, "the app cannot start")
			return
		}
		if id, ok := f.byReq[requestID]; ok {
			json.NewEncoder(w).Encode(api.OperationAccepted{OperationID: id, EventsURL: "x"}) //nolint:errcheck // The client reports a broken answer.
			return
		}
		id := fmt.Sprintf("op%d", len(f.ops)+1)
		op := api.Operation{ID: id, Kind: "handoff_start", App: name, State: "succeeded"}
		if f.failStart[name] {
			op.State = "failed"
		} else {
			f.running[name], f.recon[name] = true, id
		}
		f.ops[id], f.byReq[requestID] = op, id
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(api.OperationAccepted{OperationID: id, EventsURL: "x"}) //nolint:errcheck // The client reports a broken answer.
	case "done":
		switch {
		case a.Done:
			refuse(w, http.StatusConflict, "the app is done already")
			return
		case operation == "" && !f.running[name]:
			refuse(w, http.StatusConflict, "the app does not run")
			return
		case operation != "" && (f.ops[operation].App != name || f.ops[operation].State != "succeeded"):
			refuse(w, http.StatusConflict, "the operation did not start this app")
			return
		}
		a.Done = true
		a.Restarted = a.Restarted || operation != ""
		delete(f.recon, name)
		if f.row.Side == "source" && f.allDone() {
			f.row = api.HandoffStatus{KeyID: f.row.KeyID, Network: f.row.Network, Caller: f.row.Caller}
		}
		w.WriteHeader(http.StatusNoContent)
	case "reset":
		if f.row.Phase != "arrived" || f.row.Completed || !a.Done {
			refuse(w, http.StatusConflict, "the app cannot be reset")
			return
		}
		a.Done = false
		w.WriteHeader(http.StatusNoContent)
	default:
		refuse(w, http.StatusNotFound, "not found")
	}
}

func (f *fakeMoveAgent) allDone() bool {
	for _, a := range f.row.Apps {
		if !a.Done {
			return false
		}
	}
	return true
}
