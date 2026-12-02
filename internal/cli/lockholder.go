package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"berthy/internal/agentclient"
	"berthy/internal/api"
)

// runProgress is the progress of a deploy of every app as the CLI shows it; the only place this text is built.
func runProgress(r api.LockRun) string {
	return fmt.Sprintf("deploy of %d apps, %d done", r.Apps, r.Done)
}

// lockRun reads the run progress of a lock status reply. It is false unless v holds the apps and done counts and nothing else.
func lockRun(v any) (api.LockRun, bool) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 2 {
		return api.LockRun{}, false
	}
	_, apps := m[api.JSONField[api.LockRun]("Apps")]
	_, done := m[api.JSONField[api.LockRun]("Done")]
	raw, err := json.Marshal(m)
	var run api.LockRun
	if !apps || !done || err != nil || json.Unmarshal(raw, &run) != nil {
		return api.LockRun{}, false
	}
	return run, true
}

// printLockHolder reads the deploy lock after a 409 and prints who holds it and why, with the progress of a run or the
// holding operation. A read that fails or finds no lock prints nothing: the line only adds to the refusal already printed.
// values are the secrets the refusal line hides (the active token, a promotion's source token, entered values); the line
// hides them too.
func printLockHolder(ctx context.Context, client *http.Client, target *agentclient.Target, errout io.Writer, human bool, values ...string) {
	result, err := askAgent(ctx, client, agentURL(target.Base, target.Prefix, "lock"), target.Token, http.MethodGet, nil)
	var lock api.LockStatus
	if err != nil || result.Status != http.StatusOK || json.Unmarshal(result.Data, &lock) != nil || !lock.Locked || lock.Holder == nil {
		return
	}
	line := "deploy lock held by " + safeSecretText(*lock.Holder, values...)
	if lock.Reason != nil && *lock.Reason != "" {
		line += ": " + safeSecretText(*lock.Reason, values...)
	}
	switch {
	case lock.Run != nil:
		line += " (" + runProgress(*lock.Run) + ")"
	case lock.OperationID != nil && *lock.OperationID != "":
		line += " (operation " + safeSecretText(*lock.OperationID, values...) + ")"
	}
	fmt.Fprintln(errout, styleFor(errout, human).paint(toneInfo, line))
}
