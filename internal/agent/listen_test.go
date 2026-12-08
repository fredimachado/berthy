package agent

import (
	"testing"

	"kedgr/internal/listenaddr"
)

// TestConfigValidateChecksListen checks that Config.Validate refuses a listen address by listenaddr.Check, with its
// text, and accepts what it accepts. listenaddr's own test pins the rules.
func TestConfigValidateChecksListen(t *testing.T) {
	for _, listen := range []string{"127.0.0.1:9999", "100.64.0.9:65535", "[fd00::1]:7711", "0.0.0.0:7711", "203.0.113.7:7711", "127.0.0.1:0", "127.0.0.1"} {
		want := ""
		if err := listenaddr.Check(listen); err != nil {
			want = err.Error()
		}
		cfg := Config{Environment: "lab", Listen: listen, Tokens: []Token{{Digest: Digest("x"), Scope: "admin"}}}
		got := ""
		if err := cfg.Validate(); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("Config.Validate with listen %q = %q, want %q", listen, got, want)
		}
	}
}
