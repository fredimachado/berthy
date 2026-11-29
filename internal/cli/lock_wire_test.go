package cli

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLockCommandWire(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"acquire", []string{"lock", "acquire", "-m", "compat"}, `{"dry_run":false,"message":"compat"}`},
		{"release preview", []string{"lock", "release", "--dry-run"}, `{"dry_run":true,"message":""}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			args := append(tc.args, "-e", "dev", "--config", cfg)
			if code := Run(args, &out, &errout); code != 0 {
				t.Fatalf("exit %d: %s", code, errout.String())
			}
			if got != tc.want {
				t.Errorf("body = %q, want %q", got, tc.want)
			}
		})
	}
}
