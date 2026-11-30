package agentclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestCheckContextRequiresMatchingAgentIdentity(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"project":"shop","environment":"prod","version":"v0.8.0"}`, true},
		{`{"project":"todo","environment":"prod"}`, false},
		{`{`, false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tc.body) }))
		u, err := url.Parse(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		err = CheckContext(context.Background(), server.Client(), &Target{Project: "shop", Env: "prod", Base: u, Prefix: "/v1/projects/shop/environments/prod/", Token: "token"})
		server.Close()
		if (err == nil) != tc.ok {
			t.Fatalf("body %q: %v", tc.body, err)
		}
	}
}
