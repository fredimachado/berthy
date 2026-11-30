package deploy

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"berthy/internal/engine"
)

type cleanupFailureRunner struct {
	*fakeCompose
	breakCleanup func(string) error
	err          error
	dir          string
}

func (r *cleanupFailureRunner) Run(ctx context.Context, run engine.ComposeRun) ([]byte, []byte, error) {
	out, stderr, err := r.fakeCompose.Run(ctx, run)
	if r.breakCleanup != nil {
		r.dir = run.Dir
		r.err = r.breakCleanup(run.Dir)
		r.breakCleanup = nil
	}
	return out, stderr, err
}

func TestComposeCleanupFailureIsLogged(t *testing.T) {
	base := &fakeCompose{config: configOne, hashes: hashOne}
	c, _ := composeController(t, base, newComposeDocker())
	var output bytes.Buffer
	c.Log = slog.New(slog.NewJSONHandler(&output, nil))
	runner := &cleanupFailureRunner{fakeCompose: base, breakCleanup: func(dir string) error { return refuseComposeCleanup(t, dir) }}
	c.Compose = runner
	_, _, err := c.composeNamesWithLabels(context.Background(), composeReq("cleanup", composeFileOne, composeApp(false)))
	if runner.err != nil {
		t.Fatalf("fixture: %v", runner.err)
	}
	if err != nil {
		t.Fatalf("names: %v", err)
	}
	if _, err := os.Stat(runner.dir); err != nil {
		t.Fatalf("fixture did not retain the directory: %v", err)
	}
	if records := localLogs(t, &output, "compose temporary cleanup failed"); len(records) != 1 || strings.Contains(output.String(), c.StateDir) {
		t.Fatalf("want one fixed diagnostic without paths, got %s", output.String())
	}
}
