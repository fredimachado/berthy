package setup

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"kedgr/internal/agent"
	"kedgr/internal/setuptest"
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

// A move prepares the target in one run and installs in a second run of the same session. The network it takes from the
// source is set before the first run, so check probes for it and the configuration names it (plan-39 C39-7, R6-4).
func TestPrepareThenInstallFreshTargetCustomNetwork(t *testing.T) {
	exe := elfFile(t, emX86)
	f := &agentFake{probe: setuptest.NewProbeFacts("shopnet").Lines()}
	s := agentSession(t, f, exe, false, func(o *Options) {
		o.Network, o.CLIConfig = "shopnet", filepath.Join(t.TempDir(), "cli.json")
	})
	var got []StepResult
	report := func(r StepResult) { got = append(got, r) }
	if !Run(context.Background(), s, PrepareSteps(), report) {
		t.Fatalf("prepare failed: %s", statuses(got))
	}
	if !Run(context.Background(), s, slices.Concat(InstallSteps(), []Step{VerifyStep()}), report) {
		t.Fatalf("install failed: %s", statuses(got))
	}
	want := "connect=ok check=ok docker=ok swarm=ok network=ok user=changed binary=changed key=changed token=changed config=changed service=changed verify=ok"
	if statuses(got) != want {
		t.Fatalf("statuses = %s\nwant       %s", statuses(got), want)
	}
	c, ok := f.find("cat > " + configPath + ".new")
	if !ok {
		t.Fatal("no configuration was written")
	}
	file, err := agent.ParseFile(c.stdin)
	if err != nil {
		t.Fatal(err)
	}
	if cfg := file.Configs()[0]; cfg.Network != "shopnet" {
		t.Fatalf("configuration network %q, want shopnet", cfg.Network)
	}
}
