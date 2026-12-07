package setup

import (
	"slices"
	"testing"
)

func stepNames(steps []Step) []string {
	names := make([]string, len(steps))
	for i, s := range steps {
		names[i] = s.Name
	}
	return names
}

// Setup's steps are composed from named lists that a move reuses, and the composition keeps the order setup has always
// run in: verify after cli_config and cli_token, cli_key last (plan-39 C39-13).
func TestStepsOrderUnchanged(t *testing.T) {
	want := []string{"connect", "check", "docker", "swarm", "network", "user", "binary", "key", "token", "config", "service",
		"cli_config", "cli_token", "verify", "cli_key"}
	if got := stepNames(Steps()); !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	lists := map[string][]string{
		"probe":     stepNames(ProbeSteps()),
		"provision": stepNames(ProvisionSteps()),
		"prepare":   stepNames(PrepareSteps()),
		"install":   stepNames(InstallSteps()),
		"verify":    {VerifyStep().Name},
	}
	wantLists := map[string][]string{
		"probe":     {"connect", "check"},
		"provision": {"docker", "swarm", "network", "user", "binary"},
		"prepare":   {"connect", "check", "docker", "swarm", "network", "user", "binary"},
		"install":   {"key", "token", "config", "service"},
		"verify":    {"verify"},
	}
	for name, got := range lists {
		if !slices.Equal(got, wantLists[name]) {
			t.Errorf("%s steps %v, want %v", name, got, wantLists[name])
		}
	}
}
