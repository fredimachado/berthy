package agent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
)

func TestImageTagsRequestWire(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("..", "api", "testdata", "read8-image-tags-request.json"))
	if err != nil {
		t.Fatal(err)
	}
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		fmt.Fprint(w, `{"name":"acme/api","tags":["v1"]}`)
	}))
	defer registry.Close()
	host := strings.TrimPrefix(registry.URL, "http://")
	body := strings.ReplaceAll(string(fixture), "{{REGISTRY}}", host)
	f := newApprovalFixture(t, false, nil)
	synctest.Test(t, func(t *testing.T) {
		w := f.call("POST", "/images/tags", apAdminToken, body)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"tags":["v1"]`) {
			t.Fatalf("tags: %d %s", w.Code, w.Body.String())
		}
		bad := strings.TrimSuffix(body, "}") + `,"tag":"v1"}`
		w = f.call("POST", "/images/tags", apAdminToken, bad)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "invalid request") {
			t.Fatalf("tag accepted: %d %s", w.Code, w.Body.String())
		}
	})
}
