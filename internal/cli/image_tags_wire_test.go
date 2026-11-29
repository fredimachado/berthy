package cli

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestImageTagsRequestWire(t *testing.T) {
	const host = "127.0.0.1:19991"
	captured := make(chan []byte, 1)
	var duplicate atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		select {
		case captured <- b:
		default:
			duplicate.Store(true)
		}
		fmt.Fprint(w, `{"repository":"`+host+`/acme/api","tags":["v1"]}`)
	}))
	defer srv.Close()
	cfg := ingressCLIConfig(t, srv.URL)
	dir := writeAliasDir(t, "project: demo\nnetwork: demo\napps:\n  api:\n    kind: image\n    image: "+host+"/acme/api\n    roles:\n      web: {}\n")
	var out, errs bytes.Buffer
	if code := Run([]string{"versions", "api", "-e", "dev", "--project", "demo", "--config", cfg, "--manifest-dir", dir}, &out, &errs); code != 0 {
		t.Fatalf("exit %d: %q %q", code, out.String(), errs.String())
	}
	if duplicate.Load() {
		t.Fatal("duplicate tags request")
	}
	var b []byte
	select {
	case b = <-captured:
	default:
		t.Fatal("no tags request")
	}
	got := strings.ReplaceAll(string(b), host, "{{REGISTRY}}")
	path := filepath.Join("..", "api", "testdata", "read8-image-tags-request.json")

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("tags body %q want %q", got, want)
	}
}
