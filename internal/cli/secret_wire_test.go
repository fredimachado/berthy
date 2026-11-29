package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretRequestWire(t *testing.T) {
	for _, tc := range []struct {
		name, fixture string
		args          []string
		guided        bool
	}{
		{"named", "secret-set-named.json", []string{"secret", "set", "API_KEY"}, false},
		{"named preview", "secret-set-plain-preview.json", []string{"secret", "set", "API_KEY", "--dry-run"}, false},
		{"named registry", "secret-set-registry.json", []string{"secret", "set", "GHCR_TOKEN", "--registry", "ghcr.io"}, false},
		{"named registry preview", "secret-set-registry-preview.json", []string{"secret", "set", "GHCR_TOKEN", "--registry", "ghcr.io", "--dry-run"}, false},
		{"delete", "secret-delete.json", []string{"secret", "delete", "API_KEY", "--dry-run"}, false},
		{"guided", "secret-set-guide.json", []string{"secret", "set"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("..", "api", "testdata", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			var got string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					fmt.Fprint(w, `[]`)
					return
				}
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
			if tc.guided {
				fakeTerminal(t, "fixture-value")
				dir := secretManifestDir(t, "project: demo\nnetwork: overlay\napps:\n  api:\n    kind: image\n    image: example.com/api\n    env:\n      secret: [API_KEY]\n    roles:\n      web:\n        port: 8080\n")
				args = append(args, "--manifest-dir", dir)
			} else if strings.HasPrefix(tc.name, "named") {
				withStdin(t, "fixture-value\n")
			}
			if code := Run(args, &out, &errout); code != 0 {
				t.Fatalf("exit %d out %q err %q", code, out.String(), errout.String())
			}
			if got != string(want) {
				t.Fatalf("body %q want %q", got, want)
			}
		})
	}
}

func TestSecretReadersKeepLastRawMember(t *testing.T) {
	t.Run("inventory", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `[{"name":"API_KEY","registry":42,"registry":""}]`)
		}))
		defer server.Close()
		u, err := url.Parse(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		var out, errout bytes.Buffer
		rows, ok := storedSecrets(context.Background(), server.Client(), u, "", &out, &errout, true)
		if !ok || len(rows) != 1 || rows[0].Name != "API_KEY" || rows[0].Registry != "" {
			t.Fatalf("rows %+v ok %v err %q", rows, ok, errout.String())
		}
	})
	t.Run("held plan", func(t *testing.T) {
		body := []byte(`{"approval_id":"ap1","expires":"2030-01-01T00:00:00Z","plan":{"action":"secret set","name":"API_KEY","registry":"","exists":false,"services":42,"services":[]}}`)
		var out bytes.Buffer
		if !reportGuideHeld(body, "fixture-value", "API_KEY", "", &out, "") {
			t.Fatalf("held plan refused: %s", out.String())
		}
	})
	t.Run("guided acknowledgment", func(t *testing.T) {
		fakeTerminal(t, "fixture-value")
		var bodies []string
		server := answeringAgent(&bodies, `[]`, `{"ok":true,"registry":42,"registry":""}`)
		defer server.Close()
		cfg := ingressCLIConfig(t, server.URL)
		dir := secretManifestDir(t, "project: demo\nnetwork: overlay\napps:\n  api:\n    kind: image\n    image: example.com/api\n    env:\n      secret: [API_KEY]\n    roles:\n      web:\n        port: 8080\n")
		var out, errout bytes.Buffer
		if code := Run([]string{"secret", "set", "-e", "dev", "--config", cfg, "--manifest-dir", dir}, &out, &errout); code != 0 {
			t.Fatalf("exit %d err %q", code, errout.String())
		}
	})
}
