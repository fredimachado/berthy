package agentclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadResponseWire(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "api", "testdata", "read8-agent-unprotected.golden"))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.ReplaceAll(strings.ReplaceAll(string(b), "{{HOST}}", "box"), "{{VERSION}}", "v1.2.3")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
	defer srv.Close()
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	target := &Target{Base: base, Prefix: "/", Project: "demo", Env: "lab", Token: "fixture"}
	got, err := AgentVersion(context.Background(), http.DefaultClient, target)
	if err != nil || got != "v1.2.3" {
		t.Fatalf("version %q %v", got, err)
	}
	protection, err := AgentProtection(context.Background(), http.DefaultClient, target)
	if err != nil || protection != ProtectionUnprotected {
		t.Fatalf("protection %v %v", protection, err)
	}
	protectedBody, err := os.ReadFile(filepath.Join("..", "api", "testdata", "read8-agent-configured.golden"))
	if err != nil {
		t.Fatal(err)
	}
	body = strings.ReplaceAll(strings.ReplaceAll(string(protectedBody), "{{HOST}}", "box"), "{{VERSION}}", "v1.2.3")
	if !AgentProtected(context.Background(), http.DefaultClient, target) {
		t.Fatal("configured protection was not read")
	}

}

func TestConfiguredProtectionWire(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "api", "testdata", "read8-agent-configured.golden"))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.ReplaceAll(strings.ReplaceAll(string(b), "{{HOST}}", "box"), "{{VERSION}}", "v1.2.3")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
	defer srv.Close()
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !AgentProtected(context.Background(), http.DefaultClient, &Target{Base: base, Prefix: "/", Token: "fixture"}) {
		t.Fatal("configured protection was not read")
	}
}
