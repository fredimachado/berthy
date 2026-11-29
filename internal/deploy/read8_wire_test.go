package deploy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestIngressStatusWire(t *testing.T) {
	v := IngressStatus{Configured: true, Tunnel: &TunnelStatus{Name: "tun", ID: "id", Status: "healthy", Connections: 2}, Cloudflare: "available", Connector: []RoleStatus{{Role: "connector", Service: "svc", Running: 1, Desired: 2}}, Routes: []RouteStatus{{Hostname: "example.test", App: "api", Role: "web", Target: "service", DNS: "managed"}}, Problems: []string{"problem"}}
	got, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("..", "api", "testdata", "read8-ingress.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("ingress %s want %s", got, want)
	}
}
