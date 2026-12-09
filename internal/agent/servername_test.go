package agent

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"kedgr/internal/state"
)

// The agent's server is named by agent.json's server, which setup writes from the manifest's servers, or else by the
// hostname. The cluster checks name the same server as the engine.
func TestAgentServerNameFromFile(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		t.Fatalf("hostname unavailable: %v", err)
	}
	base, err := json.Marshal(testFile(testHosted("shop", "prod", "shop-prod")))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, key, want string }{
		{"set", `,"server":"edge"`, "edge"},
		{"absent", "", hostname},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := ParseFile([]byte(string(base[:len(base)-1]) + tc.key + "}"))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := f.ServerName(); err != nil || got != tc.want {
				t.Errorf("server name %q, %v; want %q", got, err, tc.want)
			}
		})
	}

	sh, f, _, _ := clusterRouteFile(t)
	f.Server = "edge"
	h := openClusterRouteHost(t, sh, f)
	ctx := context.Background()
	if err := h.cluster.store.PutCheck(ctx, state.CheckState{Name: "public_ports", State: "warning"}); err != nil {
		t.Fatal(err)
	}
	rows, err := h.cluster.CheckRows(ctx)
	if err != nil || len(rows) != 1 || rows[0].Server != "edge" {
		t.Errorf("cluster check rows %+v, %v; want the server edge", rows, err)
	}
}
