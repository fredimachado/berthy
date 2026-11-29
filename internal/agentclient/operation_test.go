package agentclient

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type operationTestTransport func(*http.Request) (*http.Response, error)

func (f operationTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type failedOperationBody struct{}

func TestBackoff(t *testing.T) {
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second, 15 * time.Second}
	for i, w := range want {
		if got := RetryBackoff(i + 1); got != w {
			t.Errorf("RetryBackoff(%d) = %v, want %v", i+1, got, w)
		}
	}
}

func TestOperationHintLeavesSafeIDsUnchanged(t *testing.T) {
	for _, id := range []string{"op", "op-real", "0123456789abcdef0123456789abcdef"} {
		if got := operationHintArg(id, false); got != id {
			t.Errorf("operationHintArg(%q) = %q", id, got)
		}
	}
}

func (failedOperationBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (failedOperationBody) Close() error             { return nil }

func TestReadOperationUsesScopedStatusEndpoint(t *testing.T) {
	const wire = `{"id":"op/a%2Fb ?","state":"running","reason":"warming up"}`
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		cut, open bool
		wantErr   error
		wantData  string
		wantState string
	}{
		{name: "success", status: 200, body: wire, wantData: wire, wantState: "running"},
		{name: "refusal", status: 403, body: `{"message":"refused"}`, wantData: `{"message":"refused"}`},
		{name: "refusal with cut body", status: 503, cut: true},
		{name: "invalid state", status: 200, body: `{"state":"unknown"}`, wantErr: ErrInvalidResponse},
		{name: "invalid JSON", status: 200, body: wire + "{}", wantErr: ErrInvalidResponse},
		{name: "oversized", status: 200, body: wire + strings.Repeat(" ", 1<<20), wantErr: ErrInvalidResponse},
		{name: "transport cut", status: 200, cut: true, wantErr: io.ErrUnexpectedEOF},
		{name: "transport open", open: true, wantErr: io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base, _ := url.Parse("http://agent.invalid/base?unrelated=1")
				target := &Target{Base: base, Prefix: "/base/v1/projects/demo/environments/lab/", Token: "test-token"}
				attempts := 0
				client := &http.Client{Transport: operationTestTransport(func(r *http.Request) (*http.Response, error) {
					attempts++
					if r.Method != http.MethodGet || r.URL.RequestURI() != "/base/v1/projects/demo/environments/lab/operations/op%2Fa%252Fb%20%3F" || r.Header.Get("Authorization") != "Bearer test-token" {
						t.Errorf("unexpected request %s %s (authorization present: %t)", r.Method, r.URL.RequestURI(), r.Header.Get("Authorization") != "")
					}
					if tc.open {
						return nil, io.ErrUnexpectedEOF
					}
					var body io.ReadCloser = io.NopCloser(strings.NewReader(tc.body))
					if tc.cut {
						body = failedOperationBody{}
					}
					return &http.Response{StatusCode: tc.status, Body: body, Header: make(http.Header), Request: r}, nil
				})}
				op, result, err := ReadOperation(t.Context(), client, target, "op/a%2Fb ?")
				if attempts != 1 || !errors.Is(err, tc.wantErr) || result.Status != tc.status || result.Older || string(result.Data) != tc.wantData || op.State != tc.wantState {
					t.Fatalf("attempts=%d status=%d bytes=%d older=%t op=%+v err=%v", attempts, result.Status, len(result.Data), result.Older, op, err)
				}
				if tc.wantState != "" && (op.ID != "op/a%2Fb ?" || op.Reason != "warming up") {
					t.Fatalf("operation=%+v", op)
				}
			})
		})
	}
}
