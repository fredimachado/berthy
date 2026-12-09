package setup

import (
	"strings"
	"testing"

	"kedgr/internal/agent"
)

// withAgentServer is the agent's configuration with server set to name.
func withAgentServer(config, name string) string {
	return strings.Replace(config, "{", `{"server":"`+name+`",`, 1)
}

// Setup writes the agent's server when the target came from the manifest's servers, and keeps the one the file has when
// it did not.
func TestSetupWritesTheAgentServer(t *testing.T) {
	exe := elfFile(t, emX86)
	for _, tc := range []struct {
		name, existing, server string
		written                bool
	}{
		{"named by the manifest", "", "edge", true},
		{"kept without a name", "edge", "", false},
		{"named the same", "edge", "edge", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setUpAgent(t, exe)
			if tc.existing != "" {
				f.config = withAgentServer(f.config, tc.existing)
			}
			got, ok := runSteps(agentSession(t, f, exe, false, func(o *Options) { o.Server = tc.server }))
			if !ok {
				t.Fatalf("failed: %+v", got)
			}
			c, written := f.find("cat > " + configPath + ".new")
			if written != tc.written {
				t.Fatalf("written %v, want %v: %s", written, tc.written, statuses(got))
			}
			if !written {
				return
			}
			file, err := agent.ParseFile(c.stdin)
			if err != nil || file.Server != "edge" {
				t.Fatalf("server %q, %v; want edge", file.Server, err)
			}
		})
	}
}
