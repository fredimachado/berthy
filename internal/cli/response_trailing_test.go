package cli

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLockStatusRejectsTrailingData(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantCode   int
	}{
		{"garbage", `{"locked":false} garbage`, 1},
		{"two-objects", `{"locked":false}{"locked":true}`, 1},
		{"trailing-whitespace", "{\"locked\":false}\n  \n", 0},
	} {
		for _, asJSON := range []bool{false, true} {
			name := tc.name
			if asJSON {
				name += "/json"
			}
			t.Run(name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprint(w, tc.body)
				}))
				defer server.Close()
				cfg := ingressCLIConfig(t, server.URL)
				args := []string{"lock", "status", "-e", "dev", "--config", cfg}
				if asJSON {
					args = append(args, "--json")
				}
				var out, errs bytes.Buffer
				code := Run(args, &out, &errs)
				if code != tc.wantCode {
					t.Fatalf("exit %d, want %d; stdout %q stderr %q", code, tc.wantCode, out.String(), errs.String())
				}
				if tc.wantCode == 1 {
					if errs.String() != "invalid agent response\n" || out.Len() != 0 {
						t.Fatalf("stdout %q stderr %q, want empty stdout and invalid agent response", out.String(), errs.String())
					}
					return
				}
				if errs.Len() != 0 {
					t.Fatalf("stderr %q, want empty", errs.String())
				}
				if asJSON {
					if !strings.Contains(out.String(), `"locked"`) || !strings.Contains(out.String(), "false") {
						t.Fatalf("stdout %q, want lock status JSON", out.String())
					}
					return
				}
				if !strings.Contains(out.String(), "false") {
					t.Fatalf("stdout %q, want unlocked lock status", out.String())
				}
			})
		}
	}
}

func TestDescribeRejectsTrailingData(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantCode   int
	}{
		{"garbage", `{"name":"api"} garbage`, 1},
		{"two-objects", `{"name":"api"}{"name":"other"}`, 1},
		{"trailing-whitespace", "{\"name\":\"api\"}\n  \n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			cfg := ingressCLIConfig(t, server.URL)
			var out, errs bytes.Buffer
			code := Run([]string{"describe", "api", "-e", "dev", "--config", cfg}, &out, &errs)
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d; stdout %q stderr %q", code, tc.wantCode, out.String(), errs.String())
			}
			if tc.wantCode == 1 {
				if errs.String() != "invalid agent response\n" || out.Len() != 0 {
					t.Fatalf("stdout %q stderr %q, want empty stdout and invalid agent response", out.String(), errs.String())
				}
				return
			}
			if errs.Len() != 0 {
				t.Fatalf("stderr %q, want empty", errs.String())
			}
			if !strings.Contains(out.String(), "api") {
				t.Fatalf("stdout %q, want describe text", out.String())
			}
		})
	}
}

func TestHistoryRejectsTrailingData(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantCode   int
	}{
		{"garbage", `[{"app":"api"}] garbage`, 1},
		{"two-objects", `[{"app":"api"}][{"app":"other"}]`, 1},
		{"trailing-whitespace", "[{\"app\":\"api\"}]\n  \n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			cfg := ingressCLIConfig(t, server.URL)
			var out, errs bytes.Buffer
			code := Run([]string{"history", "api", "-e", "dev", "--config", cfg}, &out, &errs)
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d; stdout %q stderr %q", code, tc.wantCode, out.String(), errs.String())
			}
			if tc.wantCode == 1 {
				if errs.String() != "invalid agent response\n" || out.Len() != 0 {
					t.Fatalf("stdout %q stderr %q, want empty stdout and invalid agent response", out.String(), errs.String())
				}
				return
			}
			if errs.Len() != 0 {
				t.Fatalf("stderr %q, want empty", errs.String())
			}
			if !strings.Contains(out.String(), "api") {
				t.Fatalf("stdout %q, want history text", out.String())
			}
		})
	}
}

func TestDryRunDeployRejectsTrailingData(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantCode   int
	}{
		{"garbage", `{"app":"api","roles":["web"],"diff":{"same":true}} garbage`, 1},
		{"two-objects", `{"app":"api","roles":["web"],"diff":{"same":true}}{"app":"other"}`, 1},
		{"trailing-whitespace", "{\"app\":\"api\",\"roles\":[\"web\"],\"diff\":{\"same\":true}}\n  \n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := planDiffAgent(t, tc.body)
			var out, errs bytes.Buffer
			code := Run([]string{"deploy", "api", "--version", "v1", "-e", "dev", "--config", cfg, "--manifest-dir", apiManifestDir(t), "--dry-run"}, &out, &errs)
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d; stdout %q stderr %q", code, tc.wantCode, out.String(), errs.String())
			}
			if tc.wantCode == 1 {
				if errs.String() != "invalid agent response\n" || out.Len() != 0 {
					t.Fatalf("stdout %q stderr %q, want empty stdout and invalid agent response", out.String(), errs.String())
				}
				return
			}
			if errs.Len() != 0 {
				t.Fatalf("stderr %q, want empty", errs.String())
			}
			if !strings.Contains(out.String(), "api") {
				t.Fatalf("stdout %q, want dry-run text", out.String())
			}
		})
	}
}
