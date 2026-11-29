package cli

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestControlRequestWire(t *testing.T) {
	oldNow := tokensNow
	tokensNow = func() time.Time { return time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { tokensNow = oldNow })
	for _, tc := range []struct {
		name    string
		args    []string
		fixture string
	}{
		{"rotate execute", []string{"key", "rotate"}, "control-execute.json"},
		{"cancel execute", []string{"cancel", "op1"}, "control-execute.json"},
		{"revoke execute", []string{"token", "revoke", "compat"}, "control-execute.json"},
		{"rotate", []string{"key", "rotate", "--dry-run"}, "control-dry-run.json"},
		{"cancel", []string{"cancel", "op1", "--dry-run"}, "control-dry-run.json"},
		{"revoke", []string{"token", "revoke", "compat", "--dry-run"}, "control-dry-run.json"},
		{"resolve", []string{"recovery", "resolve", "op1", "-m", "recover", "--dry-run"}, "control-resolve.json"},
		{"reject", []string{"reject", "a1", "-m", "freeze"}, "control-reject.json"},
		{"token create", []string{"token", "create", "compat"}, "token-create.json"},
		{"token preview", []string{"token", "create", "compat", "--dry-run"}, "token-create-preview.json"},
		{"token expiry", []string{"token", "create", "compat", "--agent", "--scope", "deploy", "--expires", "2030-01-01", "--dry-run"}, "token-create-expires.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("..", "api", "testdata", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			var got string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				got = string(b)
				fmt.Fprint(w, `{"ok":true}`)
			}))
			defer srv.Close()
			cfg := ingressCLIConfig(t, srv.URL)
			var out, errout bytes.Buffer
			args := append(tc.args, "-e", "dev", "--config", cfg, "--json")
			if code := Run(args, &out, &errout); code != 0 {
				t.Fatalf("exit %d: %s", code, errout.String())
			}
			if got != string(want) {
				t.Fatalf("body = %q, want %q", got, want)
			}
		})
	}
}
