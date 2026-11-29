package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berthy/internal/agentclient"
)

func TestReadResponseWire(t *testing.T) {
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return []byte(strings.ReplaceAll(string(b), "{{SUCCESS}}", "op1"))
	}
	var out, errs bytes.Buffer
	if code := printDiagnostics(&out, &errs, read("diagnostics-read.golden")); code != 0 || !strings.Contains(out.String(), "task web (api-web)") || !strings.Contains(out.String(), "failed") {
		t.Fatalf("diagnostics: %d %q %q", code, out.String(), errs.String())
	}
	applied := read("applied-read.golden")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, string(applied)) }))
	defer srv.Close()
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := readApplied(context.Background(), http.DefaultClient, &agentclient.Target{Base: base, Prefix: "/", Token: "fixture"}, "api")
	if err != nil || !found || got.ID != 1 || got.Digest != "sha256:wire" || got.Tag != "v1" {
		t.Fatalf("applied: %+v %t %v", got, found, err)
	}
}
