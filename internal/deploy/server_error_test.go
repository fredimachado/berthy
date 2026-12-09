package deploy

import (
	"testing"

	"kedgr/internal/engine"
)

// Each ServerError has its fixed text, which PublicMessage shows for every kind of server name: a kedgr.server label, a
// hostname and a node ID prefix. A name outside that grammar is not shown.
func TestServerErrorsArePublic(t *testing.T) {
	texts := map[engine.ServerFault]string{
		engine.ServerUnreachable:  "is unreachable",
		engine.ServerRefused:      "refused the agent's node token",
		engine.ServerMismatch:     "answers as another node",
		engine.ServerUnsupported:  "runs a node this agent does not support",
		engine.ServerUnregistered: "has no kedgr node",
	}
	for fault, text := range texts {
		for _, name := range []string{"api2", "worker-1.example.com", "abcdefghijkl"} {
			got := (&engine.ServerError{Server: name, Fault: fault}).Error()
			if want := "server " + name + " " + text; got != want || !PublicMessage(got) {
				t.Errorf("fault %d of %s: %q (public %t), want %q", fault, name, got, PublicMessage(got), want)
			}
		}
	}
	// The remedy follows in slice 5, which builds the setup that registers a server and upgrades its node.
	for _, s := range []string{"server x; rm -rf is unreachable", "server  is unreachable", "server -x is unreachable", "server x is down",
		"server x has no kedgr node; set it up with kedgr setup", "server x runs a node this agent does not support; upgrade it with kedgr setup"} {
		if PublicMessage(s) {
			t.Errorf("%q is public", s)
		}
	}
}
