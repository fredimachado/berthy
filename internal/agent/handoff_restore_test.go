package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/state"
)

// restorePin is the registry digest the restored db app's postgres container ran at park.
var restorePin = "ghcr.io/acme/db@sha256:" + strings.Repeat("1", 64)

// restoreCompose is the Docker and Compose of a Compose app db whose one service, postgres, runs its pin and is ready.
type restoreCompose struct{ generateComposeEngine }

func (*restoreCompose) Run(_ context.Context, r engine.ComposeRun) ([]byte, []byte, error) {
	switch {
	case r.Args()[0] == "config" && slices.Contains(r.Args(), "--hash"):
		return []byte("postgres hash-postgres\n"), nil, nil
	case r.Args()[0] == "config":
		return []byte(`{"services":{"postgres":{"image":"ghcr.io/acme/db:1"}}}`), nil, nil
	case r.Args()[0] == "up":
		return nil, nil, nil
	case r.Args()[0] == "ps":
		return []byte(`{"ID":"postgres-1","ExitCode":0,"Service":"postgres","State":"running"}`), nil, nil
	}
	return nil, nil, fmt.Errorf("unexpected Compose arguments: %v", r.Args())
}

func (*restoreCompose) ComposeContainers(context.Context, string) ([]engine.ComposeContainer, error) {
	return []engine.ComposeContainer{{ID: "postgres-1", Service: "postgres", State: "running", Number: 1, ImageID: "id-db"}}, nil
}

func (*restoreCompose) ComposeContainerImages(_ context.Context, cs []engine.ComposeContainer) ([]engine.ComposeContainer, error) {
	out := make([]engine.ComposeContainer, 0, len(cs))
	for _, c := range cs {
		c.Image = restorePin
		out = append(out, c)
	}
	return out, nil
}

func (*restoreCompose) InspectImage(_ context.Context, ref string) (engine.Image, error) {
	return engine.Image{ID: "id-db", RepoDigests: []string{restorePin}}, nil
}

// The app declares no volume, so a volume inventory finds none.
func (*restoreCompose) InventoryContainers(context.Context) ([]engine.InventoryContainer, error) {
	return nil, nil
}

func (*restoreCompose) InspectVolume(context.Context, string) (engine.VolumeInfo, error) {
	return engine.VolumeInfo{}, &engine.StatusError{Code: 404}
}

func (*restoreCompose) InspectContainer(_ context.Context, id string) (engine.ContainerSnapshot, error) {
	zero := 0
	return engine.ContainerSnapshot{ID: id, State: "running", Running: true, Health: "none", RestartCount: &zero}, nil
}

// A handoff start on a restoring source applies a new release with the recorded digest. When the start's response is
// lost, GET handoff?running=1 still answers, names that start as the app's Reconcile, and done with it ends the restore
// (review S5-F1).
func TestRestoringSourceReconcilesAStartWhoseResponseWasLost(t *testing.T) {
	f := newApprovalFixtureWithOpener(t, false, nil, state.Open)
	f.ctrl.StateDir = f.dir
	compose := &restoreCompose{}
	f.ctrl.Engine, f.ctrl.Hosts, f.ctrl.Compose = compose, hostOf(compose), compose
	const attempt = "00112233445566ff"
	deploy := `{"app":"db","request_id":"deploy-db","compose_file":"services:\n  postgres:\n    image: ghcr.io/acme/db:1\n","manifest":{"project":"demo","network":"overlay","apps":{"db":{"kind":"compose","file":"compose.yaml"}}}}`
	synctest.Test(t, func(t *testing.T) {
		t.Cleanup(func() { drainApprovalController(t, f.ctrl) })
		if w := f.callWithContext(t.Context(), http.MethodPost, "/deploys", apAdminToken, deploy); w.Code != http.StatusAccepted {
			t.Fatalf("deploy = %d %s", w.Code, w.Body)
		}
		drainApprovalController(t, f.ctrl)
		parked, err := f.s.Applied(t.Context(), "db")
		if err != nil {
			t.Fatal(err)
		}
		row := state.Handoff{Phase: state.HandoffRestoring, Side: state.HandoffSource, Attempt: attempt, From: "10.0.0.1:7443", To: "10.0.0.2:7443", Since: time.Now()}
		if err := f.s.SetHandoffForTest(t.Context(), row); err != nil {
			t.Fatal(err)
		}
		app := state.HandoffApp{Name: "db", Release: parked.ID, Digest: parked.Digest, Compose: true, Pins: map[string]string{"postgres": restorePin}, Since: time.Now()}
		if err := f.s.SetHandoffAppForTest(t.Context(), app); err != nil {
			t.Fatal(err)
		}

		status := func() api.HandoffStatus {
			t.Helper()
			w := f.callWithContext(t.Context(), http.MethodGet, "/handoff?running=1", apAdminToken, "")
			var got api.HandoffStatus
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
				t.Fatalf("GET handoff?running=1 = %d %s", w.Code, w.Body)
			}
			return got
		}
		if before := status(); len(before.Apps) != 1 || before.Apps[0].Reconcile != "" {
			t.Fatalf("before the start: apps %+v, want db with nothing to reconcile", before.Apps)
		}

		// The start is admitted and runs; its response never reaches the CLI.
		start := `{"attempt":"` + attempt + `","release_id":` + strconv.FormatInt(parked.ID, 10) + `,"request_id":"start-1"}`
		if w := f.callWithContext(t.Context(), http.MethodPost, "/handoff/apps/db/start", apAdminToken, start); w.Code != http.StatusAccepted {
			t.Fatalf("start = %d %s", w.Code, w.Body)
		}
		drainApprovalController(t, f.ctrl)
		if applied, err := f.s.Applied(t.Context(), "db"); err != nil || applied.ID == parked.ID || applied.Digest != parked.Digest {
			t.Fatalf("applied %+v %v, want a new release with the recorded digest", applied, err)
		}

		after := status()
		if len(after.Apps) != 1 || !after.Apps[0].Running || after.Apps[0].Reconcile == "" {
			t.Fatalf("apps %+v, want db running with a start to reconcile", after.Apps)
		}
		if op, err := f.s.Operation(t.Context(), after.Apps[0].Reconcile); err != nil || op.Kind != "handoff_start" || op.RequestID != "start-1" || op.State != "succeeded" {
			t.Fatalf("reconcile %+v %v, want the succeeded start", op, err)
		}
		done := `{"attempt":"` + attempt + `","operation":"` + after.Apps[0].Reconcile + `"}`
		if w := f.callWithContext(t.Context(), http.MethodPost, "/handoff/apps/db/done", apAdminToken, done); w.Code != http.StatusNoContent {
			t.Fatalf("done = %d %s", w.Code, w.Body)
		}
		noHandoffRow(t, f.s)
	})
}
