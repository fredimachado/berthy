package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFullDeployRequestWire(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "api", "testdata", "deploy-requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var requests map[string]json.RawMessage
	if err := json.Unmarshal(raw, &requests); err != nil {
		t.Fatal(err)
	}
	const prefix = "/v1/projects/demo/environments/lab/"
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct {
		path string
		args []string
	}{
		{"deploys", []string{"deploy", "api", "--version", digest, "--commit", "abc123"}},
		{"rollback", []string{"rollback", "api"}},
		{"restart", []string{"restart", "api", "--role", "web"}},
		{"scale", []string{"scale", "api", "--role", "web", "--replicas", "2"}},
		{"exec", []string{"exec", "api", "--role", "web", "--", "true"}},
		{"run", []string{"run", "api", "--", "true"}},
		{"prune", []string{"prune"}},
		{"remove", []string{"remove", "api"}},
		{"destroy", []string{"destroy", "--confirm", "demo/lab"}},
		{"ingress/apply", []string{"ingress", "apply", "--commit", "abc123"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			bodies := make(chan string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if answerCapablePolicy(w, r) {
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != prefix+tc.path {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				select {
				case bodies <- string(b):
				default:
					t.Errorf("unexpected duplicate POST %s", r.URL.Path)
				}
				_, _ = io.WriteString(w, `{}`) // Run reports a failed response.
			}))
			t.Cleanup(srv.Close)
			args := []string{"-e", "lab", "--config", envCLIConfig(t, srv.URL, "lab"), "--json", "--dry-run", "--request-id", "r"}
			if tc.path == "deploys" {
				args = append(args, "--manifest-dir", secretManifestDir(t, "project: demo\nnetwork: overlay\napps:\n  api:\n    kind: image\n    image: ghcr.io/acme/api\n    roles:\n      web: {}\n"))
			} else if tc.path == "ingress/apply" {
				args = append(args, "--manifest-dir", secretManifestDir(t, strings.Replace(ingressBerthyYML, ":2026.11.0", "@sha256:"+strings.Repeat("c", 64), 1)))
			}
			args = append(append([]string{tc.args[0]}, args...), tc.args[1:]...)
			var out, errout bytes.Buffer
			if code := Run(args, &out, &errout); code != 0 {
				t.Fatalf("exit %d, out %q, err %q", code, out.String(), errout.String())
			}
			select {
			case got := <-bodies:
				if want := string(requests[tc.path]); got != want {
					t.Fatalf("body %q, want %q", got, want)
				}
			default:
				t.Fatal("no request body captured")
			}
		})
	}
}
