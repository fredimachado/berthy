package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"berthy/internal/api"
)

func TestAgentRefusalContract(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	for _, tc := range []struct {
		name, method, path, token, body string
		status                          int
		code, message                   string
	}{
		{"unauthenticated read", http.MethodGet, "/stats", "", "", http.StatusUnauthorized, "unauthorized", "unauthorized"},
		{"read token on admin route", http.MethodGet, "/operations/missing/output", apReadToken, "", http.StatusForbidden, "forbidden", "forbidden"},
		{"malformed deploy", http.MethodPost, "/deploys", apAdminToken, "{", http.StatusBadRequest, "bad_request", "invalid request"},
		{"unknown operation", http.MethodGet, "/operations/missing", apReadToken, "", http.StatusNotFound, "not_found", "not found"},
		{"never deployed", http.MethodGet, "/applied/web", apReadToken, "", http.StatusNotFound, "not_deployed", "app is not deployed"},
		{"stats before first sample", http.MethodGet, "/stats", apReadToken, "", http.StatusServiceUnavailable, "sample_not_ready", "sample not ready"},
		{"history diff with no releases", http.MethodGet, "/history/web/diff?release=1", apReadToken, "", http.StatusBadRequest, "operation_failed", "release 1 is not a release of app web"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := f.call(tc.method, tc.path, tc.token, tc.body)
			assertErrorResponse(t, w, tc.status, tc.code, tc.message)
			want := fmt.Sprintf("{\"code\":%q,\"message\":%q}\n", tc.code, tc.message)
			if w.Body.String() != want {
				t.Errorf("body = %q, want %q", w.Body.String(), want)
			}
		})
	}
}

func TestWriteAPIErrorKeepsWrappingTextPrivate(t *testing.T) {
	const bearer = "dummy-bearer-marker"
	const secret = "dummy-secret-marker"
	public := api.NewError(http.StatusServiceUnavailable, "fixture_unavailable", "fixture unavailable", errors.New(secret))
	wrapped := fmt.Errorf("authorization %s with %s: %w", bearer, secret, public)
	for _, tc := range []struct {
		name          string
		err           error
		status        int
		code, message string
	}{
		{"typed", wrapped, http.StatusServiceUnavailable, "fixture_unavailable", "fixture unavailable"},
		{"plain", errors.New(wrapped.Error()), http.StatusBadRequest, "operation_failed", "operation unavailable or invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			writeAPIError(w, tc.err)
			assertErrorResponse(t, w, tc.status, tc.code, tc.message)
			for _, marker := range []string{bearer, secret} {
				if strings.Contains(w.Body.String(), marker) {
					t.Errorf("private marker %q appears in response %q", marker, w.Body.String())
				}
			}
		})
	}
}

func assertErrorResponse(t *testing.T, w *httptest.ResponseRecorder, status int, code, message string) {
	t.Helper()
	if w.Code != status {
		t.Errorf("status = %d, want %d", w.Code, status)
	}
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode error response %q: %v", w.Body.String(), err)
	}
	want := map[string]string{"code": code, "message": message}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("response = %v, want %v", got, want)
	}
}
