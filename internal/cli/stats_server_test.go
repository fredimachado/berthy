package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func TestStatsAndDFRefuseEmptyServerFlag(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, "should not be called", http.StatusInternalServerError)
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

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"df empty --server with target", []string{"df", "--server", "", "-e", "prod", "--config", cfg, "--json"}},
		{"stats empty --server with target", []string{"stats", "--server", "", "-e", "prod", "--config", cfg, "--json"}},
		{"df --server= before target", []string{"df", "--server=", "--json"}},
		{"stats --server= before target", []string{"stats", "--server=", "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errout bytes.Buffer
			code := Run(tc.args, &out, &errout)
			if code != 2 || out.Len() != 0 || !strings.Contains(errout.String(), "--server") {
				t.Fatalf("%v: exit %d, out=%q err=%q, want exit 2 mentioning --server", tc.args, code, out.String(), errout.String())
			}
			if calls != 0 {
				t.Fatalf("%v sent %d HTTP requests, want 0", tc.args, calls)
			}
		})
	}
}
