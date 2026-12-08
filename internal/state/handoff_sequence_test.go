package state

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// ownTargetCopy is targetCopy with the key copied into the target's own directory, as setup installs it: a rotation on
// the target then changes only its own key file. It returns the target store, the snapshot's SHA-256 and the key path.
func ownTargetCopy(t *testing.T, src *Store, key string, h Handoff) (*Store, string, string) {
	t.Helper()
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.db")
	if _, err := src.Snapshot(ctx, path); err != nil {
		t.Fatal(err)
	}
	sha := fileSHA(t, path)
	if err := AdoptCopy(ctx, path, moveScope, h.Attempt, sha); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(key)
	if err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(dir, "key")
	if err := os.WriteFile(own, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	dst, err := Open(dir, own, moveScope.Environment)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dst.Close() })
	return dst, sha, own
}

// readyTarget gives m's target every image and volume of the move.
func readyTarget(t *testing.T, m move) {
	t.Helper()
	ctx := t.Context()
	apps, err := m.dst.HandoffApps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range apps {
		if err := m.dst.MarkPulled(ctx, m.h.Attempt, a.Name); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range moveVolumes {
		if err := m.dst.BeginImport(ctx, m.h.Attempt, v.Name); err != nil {
			t.Fatal(err)
		}
		if err := m.dst.FinishImport(ctx, m.h.Attempt, v.Name, int64(len(v.Name)), volumeSum(v.Name)); err != nil {
			t.Fatal(err)
		}
	}
}

// purgeAll marks every moved volume of s purged for attempt and clears the move, as PurgeHandoff does.
func purgeAll(t *testing.T, s *Store, attempt string) error {
	t.Helper()
	for _, v := range moveVolumes {
		if err := s.MarkPurged(t.Context(), attempt, v.Name, VolumePurged); err != nil {
			return err
		}
	}
	return s.ClearHandoff(t.Context(), mover, attempt)
}

// Two successive moves, A to B and then B to C, with real stores and seals: B's own completion of the first move does
// not let B, now the source of the second, be purged. Only C's completion of the second attempt, once B accepts it,
// authorizes that purge, and A's purge stays authorized by the first (plan-39 A8-4, review S8-F10).
func TestSecondMoveAuthorizesPurgeByItsOwnAttempt(t *testing.T) {
	ctx := t.Context()
	a, h1, aKey := parkedSource(t)
	b, sha1, bKey := ownTargetCopy(t, a, aKey, h1)
	first := move{src: a, dst: b, h: h1, sha: sha1}
	readyTarget(t, first)
	c1 := first.completeTarget(t)
	if err := a.AcceptCompletion(ctx, mover, h1.Attempt, c1); err != nil {
		t.Fatal(err)
	}

	h2, err := b.BeginPark(ctx, mover, moveTo, "192.0.2.3:7443", []FileToken{}, parkList(t, b))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.FinishPark(ctx, h2.Attempt, moveVolumes); err != nil {
		t.Fatal(err)
	}
	h2 = wantPhase(t, b, HandoffParked)
	if h2.Attempt == h1.Attempt {
		t.Fatal("the second move reused the first attempt")
	}
	c, sha2, _ := ownTargetCopy(t, b, bKey, h2)
	second := move{src: b, dst: c, h: h2, sha: sha2}
	readyTarget(t, second)
	c2 := second.completeTarget(t)

	if h := wantPhase(t, b, HandoffMoved); h.Completed() {
		t.Fatal("B, the source of the second move, counts a completion before accepting C's")
	}
	wantConflict(t, "purging B before C's completion", purgeAll(t, b, h2.Attempt))
	wantConflict(t, "purging B by the first attempt", purgeAll(t, b, h1.Attempt))
	wantConflict(t, "B accepting the first completion for the first attempt", b.AcceptCompletion(ctx, mover, h1.Attempt, c1))
	if err := b.AcceptCompletion(ctx, mover, h2.Attempt, c1); err == nil {
		t.Fatal("B accepted the first move's completion for the second attempt")
	}
	if err := b.AcceptCompletion(ctx, mover, h2.Attempt, c2); err != nil {
		t.Fatal(err)
	}
	for _, v := range moveVolumes {
		wantConflict(t, "marking B's volume purged by the first attempt", b.MarkPurged(ctx, h1.Attempt, v.Name, VolumePurged))
		if err := b.MarkPurged(ctx, h2.Attempt, v.Name, VolumePurged); err != nil {
			t.Fatal(err)
		}
		wantConflict(t, "marking B's purged volume again by the first attempt", b.MarkPurged(ctx, h1.Attempt, v.Name, VolumePurged))
	}
	wantConflict(t, "clearing B by the first attempt", b.ClearHandoff(ctx, mover, h1.Attempt))
	if err := b.ClearHandoff(ctx, mover, h2.Attempt); err != nil {
		t.Fatal(err)
	}
	wantPhase(t, b, HandoffCleared)
	if err := purgeAll(t, a, h1.Attempt); err != nil {
		t.Fatal(err)
	}
	wantPhase(t, a, HandoffCleared)
}

// A target that sealed and then rotated its key twice still gives the seal it stored, which the original source opens
// under the key the target sealed it with; a seal made under the rotated key would not open there. The source accepts the
// stored seal and its purge proceeds (plan-39 A8-14, review S8-F10).
func TestSealAfterTwoTargetRotationsOpensAtTheSource(t *testing.T) {
	ctx := t.Context()
	a, h, aKey := parkedSource(t)
	b, sha, bKey := ownTargetCopy(t, a, aKey, h)
	m := move{src: a, dst: b, h: h, sha: sha}
	readyTarget(t, m)
	completion := m.completeTarget(t)
	// A seal of another attempt between the same addresses, as an aborted and retried move leaves, opens under the shared
	// key but is refused, whichever attempt names it.
	const other = "00112233445566aa"
	stale := sealJSON(t, b, handoffCompleteRecord, HandoffSeal{Attempt: other, From: h.From, To: h.To, Side: string(HandoffTarget)})
	wantConflict(t, "the source accepting another attempt's seal", a.AcceptCompletion(ctx, mover, h.Attempt, stale))
	wantConflict(t, "the source accepting another attempt's seal by that attempt", a.AcceptCompletion(ctx, mover, other, stale))
	before, err := os.ReadFile(bKey)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := b.RotateKey(ctx, mover, false); err != nil {
			t.Fatal(err)
		}
	}
	if after, err := os.ReadFile(bKey); err != nil || bytes.Equal(after, before) {
		t.Fatalf("the target's key did not change: %v", err)
	}
	again, err := m.sealTarget(t)
	if err != nil || !bytes.Equal(again, completion) {
		t.Fatalf("the seal after two rotations = %x, %v, want the stored %x", again, err, completion)
	}
	fresh := sealJSON(t, b, handoffCompleteRecord, HandoffSeal{Attempt: h.Attempt, From: h.From, To: h.To, Side: string(HandoffTarget)})
	if err := a.AcceptCompletion(ctx, mover, h.Attempt, fresh); err == nil {
		t.Fatal("the source opened a seal made under the target's rotated key")
	}
	wantConflict(t, "purging the source before it accepts the seal", purgeAll(t, a, h.Attempt))
	if err := a.AcceptCompletion(ctx, mover, h.Attempt, again); err != nil {
		t.Fatal(err)
	}
	if err := purgeAll(t, a, h.Attempt); err != nil {
		t.Fatal(err)
	}
	wantPhase(t, a, HandoffCleared)
}

// A moved source with no recorded volume is cleared only after it stores its completion: with nothing to mark purged,
// ClearHandoff's own check is all that stands between it and a clear (review S8-F10).
func TestClearNeedsTheCompletionWithoutVolumes(t *testing.T) {
	ctx := t.Context()
	s, _, _ := testStore(t)
	h := Handoff{Phase: HandoffMoved, Side: HandoffSource, Attempt: "00112233445566ff", From: "192.0.2.1:7443", To: moveTo, Since: time.Now()}
	if err := s.SetHandoffForTest(ctx, h); err != nil {
		t.Fatal(err)
	}
	wantConflict(t, "clearing a source without its completion", s.ClearHandoff(ctx, mover, h.Attempt))
	h.Completion, h.CompletionAttempt, h.CompletionFrom, h.CompletionTo = []byte("sealed"), h.Attempt, h.From, h.To
	if err := s.SetHandoffForTest(ctx, h); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearHandoff(ctx, mover, h.Attempt); err != nil {
		t.Fatal(err)
	}
	wantPhase(t, s, HandoffCleared)
}
