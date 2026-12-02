package agentclient

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
)

const (
	identityPrefix = "/v1/projects/demo/environments/dev/"
	identityToken  = "identity-test-token"
)

type identityRequest struct {
	method, path, authorization string
}

func identityAgent(t *testing.T, status int, body string) (*Target, *httptest.Server, func() []identityRequest) {
	t.Helper()
	var mu sync.Mutex
	var requests []identityRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, identityRequest{r.Method, r.URL.Path, r.Header.Get("Authorization")})
		mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body) //nolint:errcheck // The client observes a failed response write.
	}))
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	target := &Target{Project: "demo", Env: "dev", Base: base, Prefix: identityPrefix, Token: identityToken}
	return target, server, func() []identityRequest {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(requests)
	}
}

func TestTokenIdentityReadsTheScopeAndTheAgentMark(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want Identity
	}{
		{"deploy agent with another member", `{"scope":"deploy","agent":true,"later":1}`, Identity{Scope: "deploy", Agent: true}},
		{"personal admin", `{"scope":"admin","agent":false}`, Identity{Scope: "admin", Agent: false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, _, requests := identityAgent(t, http.StatusOK, tc.body)
			got, err := TokenIdentity(t.Context(), NewHTTPClient(), target)
			if err != nil || got != tc.want {
				t.Errorf("TokenIdentity = %+v, %v, want %+v, nil", got, err, tc.want)
			}
			want := []identityRequest{{http.MethodGet, identityPrefix + "whoami", "Bearer " + identityToken}}
			if got := requests(); !slices.Equal(got, want) {
				t.Errorf("requests = %v, want %v", got, want)
			}
		})
	}
}

func TestTokenIdentityRefusesAnAnswerThatDoesNotSayAgent(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"missing agent", `{"scope":"deploy"}`},
		{"null agent", `{"scope":"deploy","agent":null}`},
		{"string agent", `{"scope":"deploy","agent":"true"}`},
		{"wrong case", `{"scope":"deploy","Agent":true}`},
		{"agent case alias", `{"scope":"deploy","agent":true,"Agent":false}`},
		{"scope case alias", `{"scope":"deploy","Scope":"read","agent":true}`},
		{"duplicate agent", `{"scope":"deploy","agent":false,"agent":true}`},
		{"unknown scope", `{"scope":"owner","agent":true}`},
		{"array", `[]`},
		{"invalid JSON", `nope`},
		{"trailing object", `{"scope":"deploy","agent":true}{}`},
		{"invalid UTF-8", `{"scope":"deploy","agent":true,"x":"` + "\xff" + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, _, _ := identityAgent(t, http.StatusOK, tc.body)
			got, err := TokenIdentity(t.Context(), NewHTTPClient(), target)
			if !errors.Is(err, ErrInvalidResponse) {
				t.Errorf("TokenIdentity = %+v, %v, want ErrInvalidResponse", got, err)
			}
		})
	}
}

func TestTokenIdentityKeepsStatusAndTransportApart(t *testing.T) {
	t.Run("not found", func(t *testing.T) {
		target, _, requests := identityAgent(t, http.StatusNotFound, `{"code":"not_found","message":"not found"}`)
		_, err := TokenIdentity(t.Context(), NewHTTPClient(), target)
		var statusErr *HTTPStatusError
		if !errors.As(err, &statusErr) || statusErr.Status != http.StatusNotFound {
			t.Errorf("TokenIdentity error = %v, want HTTPStatusError with status 404", err)
		}
		want := []identityRequest{
			{http.MethodGet, identityPrefix + "whoami", "Bearer " + identityToken},
			{http.MethodGet, "/v1/environments/dev/agent", "Bearer " + identityToken},
		}
		if got := requests(); !slices.Equal(got, want) {
			t.Errorf("requests = %v, want %v", got, want)
		}
	})
	t.Run("transport", func(t *testing.T) {
		target, server, _ := identityAgent(t, http.StatusOK, `{"scope":"deploy","agent":true}`)
		server.Close()
		_, err := TokenIdentity(t.Context(), NewHTTPClient(), target)
		var statusErr *HTTPStatusError
		if err == nil || errors.As(err, &statusErr) || errors.Is(err, ErrInvalidResponse) {
			t.Errorf("TokenIdentity error = %v, want a transport failure", err)
		}
	})
}
