package agent

import "testing"

// TestCheckListenKeepsTheAgentRules pins the listen rules the agent and kedgr node share: a specific loopback, private or
// VPN address with a port from 1 to 65535.
func TestCheckListenKeepsTheAgentRules(t *testing.T) {
	for _, c := range []struct {
		listen, err string
	}{
		{"127.0.0.1:9999", ""},
		{"10.0.0.5:7711", ""},
		{"192.168.1.2:1", ""},
		{"100.64.0.9:65535", ""},
		{"[::1]:7711", ""},
		{"[fd00::1]:7711", ""},
		{"0.0.0.0:7711", "listen address must be a loopback, private, or VPN IP"},
		{"[::]:7711", "listen address must be a loopback, private, or VPN IP"},
		{"224.0.0.1:7711", "listen address must be a loopback, private, or VPN IP"},
		{"203.0.113.7:7711", "listen address must be a loopback, private, or VPN IP"},
		{"node.example:7711", "listen address must be a loopback, private, or VPN IP"},
		{"127.0.0.1:0", "invalid listen port"},
		{"127.0.0.1:65536", "invalid listen port"},
		{"127.0.0.1:x", "invalid listen port"},
		{"127.0.0.1", "invalid listen address: address 127.0.0.1: missing port in address"},
	} {
		err := CheckListen(c.listen)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != c.err {
			t.Errorf("CheckListen(%q) = %q, want %q", c.listen, got, c.err)
		}
		cfg := Config{Environment: "lab", Listen: c.listen, Tokens: []Token{{Digest: Digest("x"), Scope: "admin"}}}
		got = ""
		if err := cfg.Validate(); err != nil {
			got = err.Error()
		}
		if got != c.err {
			t.Errorf("Config.Validate with listen %q = %q, want %q", c.listen, got, c.err)
		}
	}
}
