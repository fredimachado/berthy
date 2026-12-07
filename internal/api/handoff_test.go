package api

import "testing"

func TestValidAgentAddr(t *testing.T) {
	for s, want := range map[string]bool{
		"10.0.0.2:7443":          true,
		"[2001:db8::1]:7443":     true,
		"10.0.0.2:0":             false, // port 0
		"10.0.0.2":               false, // no port
		"010.0.0.2:7443":         false, // not canonical
		"10.0.0.2:07443":         false,
		"[2001:db8:0::1]:7443":   false,
		"[fe80::1%eth0]:7443":    false, // zone
		"agent.example.com:7443": false, // not an address
		" 10.0.0.2:7443":         false,
		"10.0.0.2:7443\n":        false,
		"":                       false,
	} {
		if got := ValidAgentAddr(s); got != want {
			t.Errorf("ValidAgentAddr(%q) = %t, want %t", s, got, want)
		}
	}
}
