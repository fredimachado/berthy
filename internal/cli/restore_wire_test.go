package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestRestoreRequestWire(t *testing.T) {
	for _, tc := range []struct {
		name, fixture string
		args          []string
	}{
		{"volume", "restore-volume.json", []string{"restore", "demo/lab/api/uploads/uploads/20261116T120000Z-1.tar.gz", "--into", "restored-1"}},
		{"command", "restore-command.json", []string{"restore", "backup.gz", "--exec", "api", "--role", "web", "--", "cat"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("..", "api", "testdata", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			bodies := make(chan string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if answerCapablePolicy(w, r) {
					return
				}
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/demo/environments/dev/restore" {
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
				select {
				case bodies <- string(b):
				default:
					t.Error("unexpected duplicate restore request")
				}
				_, _ = io.WriteString(w, `{}`)
			}))
			t.Cleanup(srv.Close)
			cfg := ingressCLIConfig(t, srv.URL)
			args := append([]string{tc.args[0], "-e", "dev", "--config", cfg, "--json", "--dry-run", "--request-id", "r"}, tc.args[1:]...)
			var out, errout bytes.Buffer
			if code := Run(args, &out, &errout); code != 0 {
				t.Fatalf("exit %d out %s err %s", code, out.String(), errout.String())
			}
			select {
			case got := <-bodies:
				if got != string(want) {
					t.Fatalf("body %q want %q", got, want)
				}
			default:
				t.Fatal("no restore request")
			}
		})
	}
}

func TestApplyRequestWire(t *testing.T) {
	bodies := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerCapablePolicy(w, r) {
			return
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/demo/environments/dev/apply" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		select {
		case bodies <- string(b):
		default:
			t.Error("unexpected duplicate apply request")
		}
		_, _ = io.WriteString(w, `{"changes":[]}`)
	}))
	t.Cleanup(srv.Close)
	cfg := ingressCLIConfig(t, srv.URL)
	dir := secretManifestDir(t, "project: demo\nnetwork: overlay\napps:\n  api:\n    kind: image\n    image: ghcr.io/acme/api\n    roles:\n      web: {}\nprobes:\n  site:\n    http: http://127.0.0.1:8080/\n")
	var out, errout bytes.Buffer
	if code := Run([]string{"apply", "-e", "dev", "--config", cfg, "--manifest-dir", dir, "--commit", "abc123", "--dry-run", "--json"}, &out, &errout); code != 0 {
		t.Fatalf("exit %d out %s err %s", code, out.String(), errout.String())
	}
	want, err := os.ReadFile(filepath.Join("..", "api", "testdata", "apply-request.json"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-bodies:
		if got != string(want) {
			t.Fatalf("body %q want %q", got, want)
		}
	default:
		t.Fatal("no apply request")
	}
}
