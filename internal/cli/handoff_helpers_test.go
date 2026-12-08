package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
		"handoff-key-id": {
			{"alpha", "dev"},
			{"alpha", "dev", "key"},
			{"alpha", "Dev", "/var/lib/kedgr/key"},
			{"alpha", "dev", "/var/lib/kedgr/key", "extra"},
		},
		"handoff-publish": {
			{"alpha", "dev"},
			{"alpha", "dev", "state"},
			{"alpha", "dev", "/var/lib/kedgr/state/"},
			{"alpha", "dev", "/var/lib/kedgr/state", attempt},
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

// handoff-key-id prints the public ID of the key in a key file, and nothing of the key; a file that holds no key is a
// fixed refusal (review S7-F3).
func TestHandoffKeyIDPrintsOnlyTheID(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	want, err := state.KeyIDOfBytes(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, key, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	if code := printHandoffKeyID(path, &out, &diag); code != 0 || out.String() != want+"\n" || diag.Len() != 0 {
		t.Fatalf("handoff-key-id: exit %d, stdout %q, stderr %q, want %q", code, out.String(), diag.String(), want)
	}
	short := filepath.Join(t.TempDir(), "short")
	if err := os.WriteFile(short, key[:16], 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := printHandoffKeyID(short, &out, &diag); code != 1 || out.Len() != 0 || diag.String() != "handoff-key-id: could not read the key\n" {
		t.Fatalf("a short key: exit %d, stdout %q, stderr %q", code, out.String(), diag.String())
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

// handoff-adopt turns an uploaded snapshot of the parked source into the target's copy, and handoff-swap puts the copy of
// a new attempt in place of an earlier one, keeping that one as state.db.discarded-<earlier attempt> (plan-39 C39-1,
// C39-16).
func TestInstalledCopyIsSideTarget(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the state helpers run on the Linux server")
	}
	const first, second = "00112233445566ff", "ffeeddccbbaa9988"
	ctx := context.Background()
	id := scope.ID{Project: "alpha", Environment: "dev"}
	src, s := helperState(t, id)
	target := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(filepath.Join(src, "key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
	upload := func(attempt, file string) {
		t.Helper()
		row := state.Handoff{Phase: state.HandoffParked, Side: state.HandoffSource, Attempt: attempt, From: "10.0.0.1:7443", To: "10.0.0.2:7443", Since: time.Now()}
		if err := s.SetHandoffForTest(ctx, row); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Snapshot(ctx, file); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		var diag bytes.Buffer
		if code := handoffHelper(ctx, handoffAdoptCommand, id, []string{id.Project, id.Environment, file, attempt, hex.EncodeToString(sum[:])}, &bytes.Buffer{}, &diag); code != 0 {
			t.Fatalf("handoff-adopt %s: exit %d, %s", attempt, code, diag.String())
		}
	}
	probe := func() state.HandoffProbe {
		t.Helper()
		p, err := state.ProbeHandoff(ctx, target, id)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	part := filepath.Join(target, "state.db.part")
	upload(first, part)
	publish := func() (int, string) {
		var diag bytes.Buffer
		return handoffHelper(ctx, handoffPublishCommand, id, []string{id.Project, id.Environment, target}, &bytes.Buffer{}, &diag), diag.String()
	}
	if code, diag := publish(); code != 0 {
		t.Fatalf("handoff-publish: exit %d, %s", code, diag)
	}
	if p := probe(); !p.HasRow || p.Handoff.Phase != state.HandoffParked || p.Handoff.Side != state.HandoffTarget || p.Handoff.Attempt != first {
		t.Fatalf("installed copy: %+v, want a parked target copy of %s", p.Handoff, first)
	}
	// A re-run only syncs the directory; a new copy beside the installed state.db is refused with exit 4.
	if code, diag := publish(); code != 0 {
		t.Fatalf("handoff-publish again: exit %d, %s", code, diag)
	}
	if err := os.WriteFile(part, []byte("another copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, diag := publish(); code != 4 || diag != "handoff-publish: the environment already has a state.db\n" {
		t.Fatalf("handoff-publish beside a state.db: exit %d, %q", code, diag)
	}
	if err := os.Remove(part); err != nil {
		t.Fatal(err)
	}

	upload(second, filepath.Join(target, "state.db.next-"+second))
	var diag bytes.Buffer
	if code := handoffHelper(ctx, handoffSwapCommand, id, []string{id.Project, id.Environment, target, second, first}, &bytes.Buffer{}, &diag); code != 0 {
		t.Fatalf("handoff-swap: exit %d, %s", code, diag.String())
	}
	if p := probe(); p.Handoff.Side != state.HandoffTarget || p.Handoff.Attempt != second {
		t.Fatalf("swapped copy: %+v, want the target copy of %s", p.Handoff, second)
	}
	if _, err := os.Lstat(filepath.Join(target, "state.db.discarded-"+first)); err != nil {
		t.Fatalf("the earlier copy was not kept: %v", err)
	}
}
