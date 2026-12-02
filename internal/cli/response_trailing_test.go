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
