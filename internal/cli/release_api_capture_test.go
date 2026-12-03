package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"berthy/internal/agent"
	"berthy/internal/deploy"
	"berthy/internal/state"
)

type releaseArtifact struct {
	File           string `json:"file"`
	Producer       string `json:"producer"`
	Method         string `json:"method"`
	Route          string `json:"route"`
	Status         int    `json:"status,omitempty"`
	Location       string `json:"location,omitempty"`
	BerthyApproval string `json:"berthy_approval,omitempty"`
	ContentType    string `json:"content_type,omitempty"`
}
type releaseSource struct {
	Tag       string            `json:"tag"`
	Commit    string            `json:"commit"`
	Artifacts []releaseArtifact `json:"artifacts"`
}

type releaseResponse struct {
	Body           []byte
	Status         int
	Location       string
	BerthyApproval string
	ContentType    string
}

const releasePrefix = "/v1/projects/demo/environments/lab/"
const releaseSecret = "capture-synthetic-secret-canary"

var releaseDeployToken = "bty.demo.lab." + strings.Repeat("2", 64)
var releaseReadToken = "bty.demo.lab." + strings.Repeat("1", 64)
var releaseAgentToken = "bty.demo.lab." + strings.Repeat("5", 64)

func captureDeployRequest(t *testing.T) []byte {
	t.Helper()
	t.Setenv("BERTHY_TOKEN_STORE", "none")
	old := newDeploymentHTTPClient
	t.Cleanup(func() { newDeploymentHTTPClient = old })
	var body []byte
	var calls int
	newDeploymentHTTPClient = func() *http.Client {
		return &http.Client{Transport: progressRoundTrip(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			calls++
			if r.Method != "POST" || r.URL.Path != releasePrefix+"deploys" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			var err error
			body, err = io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			w := httptest.NewRecorder()
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"forbidden","message":"forbidden"}`))
			return w.Result(), nil
		})}
	}
	config := envCLIConfig(t, "http://127.0.0.1:1", "lab")
	manifest := secretManifestDir(t, "project: demo\nnetwork: overlay\napps:\n  api:\n    kind: image\n    image: ghcr.io/acme/api\n    roles:\n      web: {}\n")
	var out, errs bytes.Buffer
	code := Run([]string{"deploy", "api", "-e", "lab", "--config", config, "--manifest-dir", manifest, "--version", "sha256:" + strings.Repeat("a", 64), "--commit", "abc123", "--request-id", "r"}, &out, &errs)
	if code != 1 || calls != 1 || len(body) == 0 {
		t.Fatalf("capture deploy: exit %d, calls %d, stdout %q, stderr %q", code, calls, out.String(), errs.String())
	}
	return body
}

func captureAgentResponses(t *testing.T, request []byte) map[string]releaseResponse {
	return captureAgentResponsesChecked(t, request, nil)
}

func captureAgentResponsesChecked(t *testing.T, request []byte, check func(state.Operation)) map[string]releaseResponse {
	t.Helper()
	t.Setenv("BERTHY_TOKEN_STORE", "none")
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if err := state.CopyTestDatabase(dir); err != nil {
		t.Fatal(err)
	}
	s, err := state.Open(dir, key, "lab")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	ctrl := &deploy.Controller{Store: s, Environment: "lab", Project: "demo"}
	t.Cleanup(func() {
		if err := ctrl.Drain(context.Background()); err != nil {
			t.Error(err)
		}
	})
	tokens := []agent.Token{{Name: "ci", Digest: agent.Digest(releaseDeployToken), Scope: "deploy"}, {Name: "reader", Digest: agent.Digest(releaseReadToken), Scope: "read"}, {Name: "agent", Digest: agent.Digest(releaseAgentToken), Scope: "deploy", Agent: true}}
	h := agent.NewDeploymentHandler(agent.Config{Project: "demo", Environment: "lab", Tokens: tokens}, nil, nil, ctrl)
	call := func(handler http.Handler, method, path, token string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, releasePrefix+path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	record := func(w *httptest.ResponseRecorder) releaseResponse {
		r := w.Result()
		defer r.Body.Close()
		return releaseResponse{Body: append([]byte(nil), w.Body.Bytes()...), Status: r.StatusCode, Location: r.Header.Get("Location"), BerthyApproval: r.Header.Get("Berthy-Approval"), ContentType: r.Header.Get("Content-Type")}
	}
	responses := map[string]releaseResponse{}
	accepted := call(h, "POST", "deploys", releaseDeployToken, request)
	responses["agent-accepted.golden"] = record(accepted)
	var admission struct {
		ID string `json:"operation_id"`
	}
	if err := json.Unmarshal(accepted.Body.Bytes(), &admission); err != nil || accepted.Code != 202 || admission.ID == "" {
		t.Fatalf("admission: %d %s %v", accepted.Code, accepted.Body.String(), err)
	}
	if err := ctrl.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	op, err := s.Operation(context.Background(), admission.ID)
	if err != nil || op.State != "failed" || op.Err != "deployment preflight failed" {
		t.Fatalf("operation: %+v %v", op, err)
	}
	if check != nil {
		check(op)
	}
	responses["agent-operation.golden"] = record(call(h, "GET", "operations/"+admission.ID, releaseDeployToken, nil))
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		r := httptest.NewRequest("GET", releasePrefix+"operations/"+admission.ID+"/events", nil).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+releaseDeployToken)
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() { defer close(done); h.ServeHTTP(w, r) }()
		defer func() { cancel(); <-done }()
		synctest.Wait()
		select {
		case <-done:
			responses["agent-events.golden"] = record(w)
			if err := validateReleaseReads(admission.ID, responses["agent-operation.golden"], responses["agent-events.golden"]); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("terminal stream did not finish")
		}
	})
	if err := s.PutSecret(context.Background(), state.Actor{ID: "admin"}, state.SecretInfo{Name: "API_KEY"}, []byte(releaseSecret)); err != nil {
		t.Fatal(err)
	}
	protected := agent.NewDeploymentHandler(agent.Config{Project: "demo", Environment: "lab", Protected: true, Tokens: tokens}, nil, nil, ctrl)
	held := call(protected, "POST", "lock/acquire", releaseAgentToken, []byte(`{"message":"curl -H token:`+releaseSecret+` x"}`))
	responses["agent-held.golden"] = record(held)
	if held.Code != 202 || !strings.Contains(held.Body.String(), "lock acquire") || !strings.Contains(held.Body.String(), "[redacted]") {
		t.Fatalf("held response missing redacted lock plan: status %d", held.Code)
	}
	responses["agent-bad-request.golden"] = record(call(h, "POST", "deploys", releaseDeployToken, []byte(`{`)))
	responses["agent-forbidden.golden"] = record(call(h, "POST", "deploys", releaseReadToken, request))
	if responses["agent-bad-request.golden"].Status != 400 || responses["agent-forbidden.golden"].Status != 403 {
		t.Fatal("unexpected refusal status")
	}
	return responses
}

func validateReleaseReads(id string, operation, events releaseResponse) error {
	if operation.Status != http.StatusOK {
		return fmt.Errorf("operation status %d, want 200", operation.Status)
	}
	var doc struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(operation.Body, &doc) != nil || id == "" || doc.ID != id {
		return fmt.Errorf("operation id does not match admission")
	}
	if events.Status != http.StatusOK {
		return fmt.Errorf("events status %d, want 200", events.Status)
	}
	media, _, err := mime.ParseMediaType(events.ContentType)
	if err != nil || media != "text/event-stream" {
		return fmt.Errorf("invalid events content type")
	}
	terminalCount := 0
	terminalID := ""
	_, err = readOperationEvents(bytes.NewReader(events.Body), 0, func(event operationEvent) {
		if event.Kind == "terminal" {
			terminalCount++
			var payload struct {
				Operation struct {
					ID string `json:"id"`
				} `json:"operation"`
			}
			if json.Unmarshal(event.Data, &payload) == nil {
				terminalID = payload.Operation.ID
			}
		}
	})
	if err != nil {
		return fmt.Errorf("invalid events stream: %w", err)
	}
	if terminalCount != 1 || terminalID != id {
		return fmt.Errorf("terminal event does not match admission")
	}
	return nil
}

// Capture a new release with: bash internal/cli/testdata/capture-release-api.sh v0.9.0
func TestCaptureReleaseAPI(t *testing.T) {
	dest := os.Getenv("BERTHY_RELEASE_CAPTURE_DIR")
	if dest == "" {
		t.Skip("capture destination not set")
	}
	tag, commit := os.Getenv("BERTHY_RELEASE_CAPTURE_TAG"), os.Getenv("BERTHY_RELEASE_CAPTURE_COMMIT")
	if tag == "" || len(commit) != 40 {
		t.Fatal("capture source missing")
	}
	request := captureDeployRequest(t)
	responses := captureAgentResponses(t, request)
	rows := []releaseArtifact{
		{File: "cli-deploy.golden", Producer: "cli", Method: "POST", Route: releasePrefix + "deploys"},
		{File: "agent-accepted.golden", Producer: "agent", Method: "POST", Route: releasePrefix + "deploys"},
		{File: "agent-events.golden", Producer: "agent", Method: "GET", Route: releasePrefix + "operations/{id}/events"},
		{File: "agent-operation.golden", Producer: "agent", Method: "GET", Route: releasePrefix + "operations/{id}"},
		{File: "agent-held.golden", Producer: "agent", Method: "POST", Route: releasePrefix + "lock/acquire"},
		{File: "agent-bad-request.golden", Producer: "agent", Method: "POST", Route: releasePrefix + "deploys"},
		{File: "agent-forbidden.golden", Producer: "agent", Method: "POST", Route: releasePrefix + "deploys"},
	}
	bodies := map[string][]byte{"cli-deploy.golden": request}
	for i := range rows {
		if r, ok := responses[rows[i].File]; ok {
			rows[i].Status = r.Status
			rows[i].Location = r.Location
			rows[i].BerthyApproval = r.BerthyApproval
			rows[i].ContentType = r.ContentType
			bodies[rows[i].File] = r.Body
		}
	}
	source, err := json.MarshalIndent(releaseSource{Tag: tag, Commit: commit, Artifacts: rows}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	bodies["source.json"] = append(source, '\n')
	for name, body := range bodies {
		for _, secret := range []string{releaseSecret, releaseDeployToken, releaseReadToken, releaseAgentToken, "test-token"} {
			if bytes.Contains(body, []byte(secret)) {
				t.Fatalf("%s contains a synthetic credential", name)
			}
		}
		if err := os.WriteFile(filepath.Join(dest, name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Fprintln(os.Stdout, "captured", len(bodies), "release artifacts")
}
