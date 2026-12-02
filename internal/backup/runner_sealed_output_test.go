package backup

import (
	"context"
	"errors"
	"strings"
	"testing"

	"berthy/internal/jobs"
)

// plaintextMarker stands for backup data a failing command prints: the dump it was writing, or the input it echoes back.
const plaintextMarker = "PLAINTEXT-MARKER-4f1c"

func TestAFailedEncryptedCommandBackupKeepsNoCommandOutput(t *testing.T) {
	g, cmds := commandRig(t)
	encrypt(g, "main-db")
	cmds.outcome = exited(1)
	cmds.outcome.Output = "dumping row " + plaintextMarker + "\n"
	res := g.run("main-db")
	if res.Run.Status != "failed" || res.Run.Detail != "command failed: exited with code 1" {
		t.Fatalf("run: %+v", res.Run)
	}
	if rec := g.lastRun("main-db"); strings.Contains(rec.Detail, plaintextMarker) {
		t.Fatalf("the stored detail holds the command's output: %q", rec.Detail)
	}
}

func TestAFailedEncryptedCommandRestoreKeepsNoCommandOutput(t *testing.T) {
	g, cmds, res := sealedCommandRig(t)
	cmds.outcome = jobs.Outcome{Exit: new(int), Output: "echoed " + plaintextMarker + "\n"}
	*cmds.outcome.Exit = 1
	out, err := g.runner.RestoreCommand(context.Background(), g.m, res.Key, restoreJob, "op-1")
	var failure *CommandError
	if !errors.As(err, &failure) || out.Exit == nil || *out.Exit != 1 {
		t.Fatalf("error %v, outcome %+v", err, out)
	}
	if out.Output != "" || failure.Outcome.Output != "" || failure.Error() != "exited with code 1" {
		t.Fatalf("the failure keeps the command's output: %q, %q, %q", out.Output, failure.Outcome.Output, failure.Error())
	}
}
