package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestStatsAndDFServerFlag(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path+"?"+r.URL.RawQuery)
		switch r.URL.Path {
		case "/v1/projects/shop/environments/prod/stats":
			_, _ = w.Write([]byte(`{"time":"2026-12-11T00:00:00Z","host":{},"containers":[],"containers_fresh":true}`)) //nolint:errcheck // test fixture
		case "/v1/projects/shop/environments/prod/df":
			_, _ = w.Write([]byte(`{"host":[],"host_status":"available","docker":{},"docker_status":"available"}`)) //nolint:errcheck // test fixture
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := filepath.Join(t.TempDir(), "config.json")
	raw, _ := json.Marshal(map[string]any{
		"projects": map[string]any{
			"shop": map[string]any{
				"environments": map[string]any{
					"prod": map[string]any{"url": srv.URL, "token_env": "KEDGR_TEST_TOKEN"},
				},
			},
		},
	})
	if err := os.WriteFile(cfg, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KEDGR_TEST_TOKEN", "test-token")

	var out, errout bytes.Buffer
	if code := Run([]string{"stats", "--server", "api1", "-e", "prod", "--config", cfg, "--json"}, &out, &errout); code != 0 || errout.Len() != 0 {
		t.Fatalf("stats --server: exit %d, out=%q err=%q", code, out.String(), errout.String())
	}
	out.Reset()
	errout.Reset()
	if code := Run([]string{"df", "--server", "api1", "-e", "prod", "--config", cfg, "--json"}, &out, &errout); code != 0 || errout.Len() != 0 {
		t.Fatalf("df --server: exit %d, out=%q err=%q", code, out.String(), errout.String())
	}
	want := []string{
		"/v1/projects/shop/environments/prod/stats?server=api1",
		"/v1/projects/shop/environments/prod/df?server=api1",
	}
	if len(seen) != len(want) || seen[0] != want[0] || seen[1] != want[1] {
		t.Fatalf("requests = %v, want %v", seen, want)
	}
}
