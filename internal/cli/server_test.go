package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"kedgr/internal/api"
)

// clusterServers are the servers of a two-node cluster as the agent lists them: its own manager and a drained worker with a
// label.
var clusterServers = []api.Server{
	{Name: "desktop", Role: "manager", Agent: true, Address: "172.21.112.66", State: "ready", Availability: "active", Tasks: 3, Labels: map[string]string{}, Node: "agent"},
	{Name: "worker-1", Role: "worker", Address: "10.0.0.5", State: "down", Availability: "drain", Labels: map[string]string{"zone": "b", "kedgr.server": "worker-1"}, Node: "unreachable"},
}

// serversAgent serves clusterServers at the servers route of demo/dev, and counts the requests it gets.
func serversAgent(t *testing.T, servers []api.Server) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/projects/demo/environments/dev/servers" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewEncoder(w).Encode(servers); err != nil {
			t.Errorf("encode servers: %v", err)
		}
	}))
	t.Cleanup(agent.Close)
	return agent, &requests
}

func goldenServerList(t *testing.T) string {
	t.Setenv("NO_COLOR", "1")
	agent, _ := serversAgent(t, clusterServers)
	code, out, errs := runCLI("server", "list", "-e", "dev", "--config", ingressCLIConfig(t, agent.URL))
	if code != 0 || errs != "" {
		t.Fatalf("server list exit %d, stderr %q", code, errs)
	}
	return out
}

func TestServerListPrintsTheAgentsJSON(t *testing.T) {
	agent, _ := serversAgent(t, clusterServers)
	code, out, errs := runCLI("server", "list", "--json", "-e", "dev", "--config", ingressCLIConfig(t, agent.URL))
	if code != 0 || errs != "" {
		t.Fatalf("server list --json exit %d, stderr %q", code, errs)
	}
	var got []api.Server
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got) != 2 || !got[0].Agent || got[1].Labels["zone"] != "b" {
		t.Fatalf("server list --json = %s (%v)", out, err)
	}
}

// TestServerListReadsOnlyExactMembers checks that a member whose name differs from a field's only in case does not stand
// in for it: the table shows the server's own name and role.
func TestServerListReadsOnlyExactMembers(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	body := `[{"name":"desktop","NAME":"spoofed","role":"manager","Role":"worker","agent":true}]`
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
	defer agent.Close()
	code, out, errs := runCLI("server", "list", "-e", "dev", "--config", ingressCLIConfig(t, agent.URL))
	if code != 0 || errs != "" || !strings.Contains(out, "desktop") || !strings.Contains(out, "manager (agent)") || strings.Contains(out, "spoofed") || strings.Contains(out, "worker") {
		t.Fatalf("server list exit %d, stdout %q, stderr %q", code, out, errs)
	}
}

func TestServerListMarksTerminalControlInCells(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	agent, _ := serversAgent(t, []api.Server{{Name: "evil\x1b[2J", Role: "worker", Labels: map[string]string{"k": "v\x07"}}})
	code, out, errs := runCLI("server", "list", "-e", "dev", "--config", ingressCLIConfig(t, agent.URL))
	if code != 0 || errs != "" {
		t.Fatalf("server list exit %d, stderr %q", code, errs)
	}
	if strings.ContainsAny(out, "\x1b\x07") {
		t.Fatalf("server list printed terminal control characters: %q", out)
	}
}

// TestServerListRefusesAnInvalidAnswer checks both formats: an answer that is not a list of named servers prints nothing.
func TestServerListRefusesAnInvalidAnswer(t *testing.T) {
	for _, body := range []string{`{}`, `[1]`, `not json`, `[null]`, `[{}]`, `[{"name":""}]`, `[{"name":"a"},null]`,
		// Only the exact member name counts, once.
		`[{"Name":"worker"}]`, `[{"NAME":"worker"}]`, `[{"name":"a","name":"b"}]`, `[{"name":5}]`} {
		agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
		cfg := ingressCLIConfig(t, agent.URL)
		for _, format := range [][]string{nil, {"--json"}} {
			code, out, errs := runCLI(append([]string{"server", "list", "-e", "dev", "--config", cfg}, format...)...)
			if code != 1 || out != "" || !strings.Contains(errs, "invalid agent response") {
				t.Errorf("%s %v: exit %d, stdout %q, stderr %q", body, format, code, out, errs)
			}
		}
		agent.Close()
	}
}

// TestServerListUsage checks that a missing or unknown subcommand, an extra argument and an argument after -- each exit 2
// with the usage line, before any request.
func TestServerListUsage(t *testing.T) {
	agent, requests := serversAgent(t, clusterServers)
	cfg := ingressCLIConfig(t, agent.URL)
	for _, args := range [][]string{
		{"server"},
		{"server", "show"},
		{"server", "list", "extra"},
		{"server", "list", "--", "x"},
		{"server", "--", "list"},
		// After -- nothing is a flag, not even help.
		{"server", "list", "--", "--help"},
		{"server", "list", "--", "--bogus"},
		// -- is never a flag's value either.
		{"server", "list", "-e", "--", "--help"},
		{"server", "list", "--project", "--", "--help"},
		{"server", "list", "--config", "--", "--help"},
	} {
		var out, errs bytes.Buffer
		code := Run(append(args, "-e", "dev", "--config", cfg), &out, &errs)
		if code != 2 || !strings.Contains(errs.String(), "usage: kedgr server <list|drain|activate|remove>") || out.Len() != 0 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out.String(), errs.String())
		}
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("refused commands sent %d requests", n)
	}
	if code, _, errs := runCLI("server", "list", "-e", "dev", "--config", cfg); code != 0 || requests.Load() != 1 {
		t.Fatalf("positive control: exit %d, stderr %q, requests %d", code, errs, requests.Load())
	}
}

// TestServerListRefusesOtherCommandsFlags checks that a read flag server list does not apply, such as logs' --role or
// --follow, exits 2 before any request instead of being dropped.
func TestServerListRefusesOtherCommandsFlags(t *testing.T) {
	agent, requests := serversAgent(t, clusterServers)
	cfg := ingressCLIConfig(t, agent.URL)
	for _, flags := range [][]string{{"--role", "web"}, {"--follow"}, {"-f"}, {"--tail", "5"}, {"--grep", "x"}, {"--replica", "abc123"}, {"--since", "5m"}, {"--watch"}, {"--all"}, {"--cluster"}} {
		var out, errs bytes.Buffer
		code := Run(append(append([]string{"server", "list"}, flags...), "-e", "dev", "--config", cfg), &out, &errs)
		if code != 2 || !strings.Contains(errs.String(), "unknown flag "+flags[0]) || out.Len() != 0 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", flags, code, out.String(), errs.String())
		}
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("refused flags sent %d requests", n)
	}
}

func TestServerListHelp(t *testing.T) {
	for _, args := range [][]string{{"help", "server"}, {"help", "server", "list"}, {"server", "list", "--help"}} {
		code, out, errs := runCLI(args...)
		if code != 0 || errs != "" || !strings.HasPrefix(out, "usage: kedgr server list [flags]\n") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errs)
		}
	}
}
