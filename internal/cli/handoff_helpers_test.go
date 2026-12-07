package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"kedgr/internal/scope"
	"kedgr/internal/state"
)

// Each handoff helper refuses a usage mistake with exit 2, its name and nothing on stdout, before it looks at the server.
// handoff-state prints one JSON line with the move's row and counts (plan-39 slice 6).
func TestHandoffHelpers(t *testing.T) {
	const attempt, other = "00112233445566ff", "ffeeddccbbaa9988"
	sha := strings.Repeat("a", 64)
	for name, bad := range map[string][][]string{
		"handoff-state": {
			nil,
			{"alpha", "dev"},
			{"Alpha", "dev", "/var/lib/kedgr/state"},
			{"alpha", "dev", "state"},
			{"alpha", "dev", "/var/lib/../lib/state"},
			{"alpha", "dev", "/var/lib/kedgr/state", "extra"},
		},
		"handoff-adopt": {
			{"alpha", "dev", "/var/lib/kedgr/state/state.db.part", attempt},
			{"alpha", "dev", "state.db.part", attempt, sha},
			{"alpha", "dev", "/var/lib/kedgr/state/state.db.part", "0011", sha},
			{"alpha", "dev", "/var/lib/kedgr/state/state.db.part", strings.ToUpper(attempt), sha},
			{"alpha", "dev", "/var/lib/kedgr/state/state.db.part", attempt, "abc"},
			{"alpha", "DEV", "/var/lib/kedgr/state/state.db.part", attempt, sha},
		},
		"handoff-swap": {
			{"alpha", "dev", "/var/lib/kedgr/state", attempt},
			{"alpha", "dev", "/var/lib/kedgr/state", attempt, attempt},
			{"alpha", "dev", "/var/lib/kedgr/state", attempt, "x"},
			{"alpha", "dev", "C:/state", attempt, other},
		},
	} {
		for _, args := range bad {
			var out, diag bytes.Buffer
			code := Run(append([]string{"agent", name}, args...), &out, &diag)
			if code != 2 || out.Len() != 0 || !strings.HasPrefix(diag.String(), name+": ") {
				t.Errorf("%s %q: exit %d, stdout %q, stderr %q", name, args, code, out.String(), diag.String())
			}
		}
	}

	if runtime.GOOS != "linux" {
		t.Skip("the state helpers read the state on the Linux server")
	}
	ctx := context.Background()
	id := scope.ID{Project: "alpha", Environment: "dev"}
	dir, s := helperState(t, id)
	read := func() map[string]any {
		t.Helper()
		var out, diag bytes.Buffer
		if code := printHandoffState(ctx, dir, id, &out, &diag); code != 0 || diag.Len() != 0 {
			t.Fatalf("handoff-state exit %d, stderr %q", code, diag.String())
		}
		if lines := strings.Count(out.String(), "\n"); lines != 1 || !strings.HasSuffix(out.String(), "\n") {
			t.Fatalf("handoff-state printed %q, want one line", out.String())
		}
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("handoff-state printed %q: %v", out.String(), err)
		}
		return got
	}
	if got := read(); got["has_row"] != false || got["key_id"] == "" {
		t.Fatalf("no move: %v", got)
	}
	row := state.Handoff{Phase: state.HandoffParked, Side: state.HandoffTarget, Attempt: attempt, From: "10.0.0.1:7443", To: "10.0.0.2:7443", Since: time.Now()}
	if err := s.SetHandoffForTest(ctx, row); err != nil {
		t.Fatal(err)
	}
	got := read()
	if got["has_row"] != true || got["phase"] != "parked" || got["side"] != "target" || got["attempt"] != attempt {
		t.Fatalf("parked target: %v", got)
	}
	for _, key := range []string{"completion", "receipt", "from", "to"} {
		if _, ok := got[key]; ok {
			t.Fatalf("handoff-state prints %s: %v", key, got)
		}
	}
}

// has-applied-apps answers moving for an environment that is being moved away or has moved, so a removal can name the
// move; a copy arriving here is not moving (plan-39 N39-9).
func TestAppliedAppsProbeAnswersMoving(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the probe runs on the Linux server")
	}
	ctx := context.Background()
	id := scope.ID{Project: "alpha", Environment: "dev"}
	dir, s := helperState(t, id)
	for _, tc := range []struct {
		phase state.HandoffPhase
		side  state.HandoffSide
		want  string
	}{
		{state.HandoffParked, state.HandoffSource, "moving\n"},
		{state.HandoffMoved, state.HandoffSource, "moving\n"},
		{state.HandoffParked, state.HandoffTarget, "empty\n"},
		{state.HandoffRestoring, state.HandoffSource, "empty\n"},
	} {
		row := state.Handoff{Phase: tc.phase, Side: tc.side, Attempt: "00112233445566ff", From: "10.0.0.1:7443", To: "10.0.0.2:7443", Since: time.Now()}
		if err := s.SetHandoffForTest(ctx, row); err != nil {
			t.Fatal(err)
		}
		var out, diag bytes.Buffer
		if code := printAppliedApps(ctx, dir, id, &out, &diag); code != 0 || out.String() != tc.want {
			t.Errorf("%s %s: exit %d, stdout %q, stderr %q, want %q", tc.side, tc.phase, code, out.String(), diag.String(), tc.want)
		}
	}
}

// helperState is a claimed, empty state of id in a private directory, open as the agent holds it.
func helperState(t *testing.T, id scope.ID) (string, *state.Store) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := state.CopyTestDatabase(dir); err != nil {
		t.Fatal(err)
	}
	s, err := state.Open(dir, key, id.Environment)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.Claim(context.Background(), id.Project); err != nil {
		t.Fatal(err)
	}
	return dir, s
}
