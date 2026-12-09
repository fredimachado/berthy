package agent

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"kedgr/internal/state"
)

// A server that is not a key of the manifest's servers is refused with a fixed error that does not repeat it, so a
// hand-edited name never reaches the checks, the stats or the server list. Parsing refuses it, for a caller such as setup
// recovery that reads agent.json without validating it, and so does Validate. Without the key the hostname still names
// the server.
func TestAgentFileRefusesAMalformedServer(t *testing.T) {
	const want = "server must be a name of the manifest's servers: lowercase letters, digits, - and _"
	parse := map[string]func([]byte) error{
		"ParseFile": func(b []byte) error { _, err := ParseFile(b); return err },
		"ParseFileWithClusterPresence": func(b []byte) error {
			_, _, err := ParseFileWithClusterPresence(b)
			return err
		},
	}
	for _, name := range []string{"edge 1", "edge\n", "Edge", "-edge", "edge.example", strings.Repeat("a", 254), strings.Repeat("a", 64)} {
		f := testFile(testHosted("shop", "prod", "shop-prod"))
		f.Server = name
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		for parser, read := range parse {
			if err := read(b); err == nil || err.Error() != "agent.json: "+want {
				t.Errorf("%s(%q): %v, want %q", parser, name, err, "agent.json: "+want)
			}
		}
		if err := f.Validate(); err == nil || err.Error() != want {
			t.Errorf("Validate(%q): %v, want %q", name, err, want)
		}
	}
	for _, name := range []string{"", "edge", "api-1", "db_2", strings.Repeat("a", 63)} {
		f := testFile(testHosted("shop", "prod", "shop-prod"))
		f.Server = name
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		for parser, read := range parse {
			if err := read(b); err != nil {
				t.Errorf("%s(%q): %v", parser, name, err)
			}
		}
		if err := f.Validate(); err != nil {
			t.Errorf("Validate(%q): %v", name, err)
		}
	}
}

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
