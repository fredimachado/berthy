//go:build linux

package state

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"syscall"
	"testing"
	"time"
)

// copyFiles copies the named files of from into a new private directory.
func copyFiles(t *testing.T, from string, names ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(from, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestProbeReadsCleanlyStoppedWAL(t *testing.T) {
	ctx := context.Background()
	// The private copy openReadOnly may take goes under TMPDIR; it must be gone afterwards.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	src, h, _ := parkedSource(t)
	dir := filepath.Dir(src.keyFile)
	if _, err := src.db.ExecContext(ctx, `PRAGMA wal_autocheckpoint=0; UPDATE handoff_volumes SET status='purged' WHERE name='dev_cache'`); err != nil {
		t.Fatal(err)
	}
	want := HandoffProbe{
		Handoff: h, HasRow: true, Purged: 1, KeyID: src.KeyID(),
		Tokens: []FileToken{{Name: "bot", Digest: "digest-bot", Scope: "read", Agent: true}, {Name: "ci", Digest: "digest-ci", Scope: "deploy"}},
	}
	probe := func(name, dir string) {
		t.Helper()
		before := dirContents(t, dir)
		got, err := ProbeHandoff(ctx, dir, moveScope)
		if err != nil {
			t.Fatalf("%s: probe: %v", name, err)
		}
		got.Handoff.Since, want.Handoff.Since = got.Handoff.Since.UTC(), want.Handoff.Since.UTC()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: probe = %+v, want %+v", name, got, want)
		}
		after := dirContents(t, dir)
		if name == "both sidecars" {
			// A running agent's shared memory is where every reader takes its read mark, so it is the one file a reader
			// of a live database changes. The database and the WAL stay as they are.
			after["state.db-shm"] = before["state.db-shm"]
		}
		if !maps.Equal(before, after) {
			t.Fatalf("%s: probe changed the directory: %v", name, changedFiles(before, after))
		}
		if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
			t.Fatalf("%s: probe left %v in TMPDIR, %v", name, left, err)
		}
	}

	// An open store has both sidecars, and the probe reads the committed WAL.
	probe("both sidecars", dir)
	// A WAL with no shared memory, as a copy of a running agent's files has.
	probe("WAL alone", copyFiles(t, dir, "state.db", "state.db-wal"))
	if _, err := src.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	probe("shared memory alone", copyFiles(t, dir, "state.db", "state.db-shm"))
	// A cleanly stopped agent leaves neither.
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Lstat(filepath.Join(dir, "state.db"+suffix)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a closed store left %s: %v", suffix, err)
		}
	}
	probe("cleanly stopped", dir)
}

// changedFiles names each file that appeared, went away or changed between before and after.
func changedFiles(before, after map[string]string) []string {
	var names []string
	for name, b := range before {
		if a, ok := after[name]; !ok || a != b {
			names = append(names, name)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			names = append(names, name)
		}
	}
	return names
}

func TestHasAppliedAppsKeepsMovedApplied(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		phase   HandoffPhase
		side    HandoffSide
		applied bool
	}{
		{"", "", true}, {HandoffStopping, HandoffSource, true}, {HandoffParked, HandoffSource, true},
		{HandoffMoved, HandoffSource, true}, {HandoffRestoring, HandoffSource, true}, {HandoffArrived, HandoffTarget, true},
		{HandoffCleared, HandoffSource, false}, {HandoffParked, HandoffTarget, false},
	} {
		s, dir, _ := handoffStore(t, "web")
		if c.phase != "" {
			setHandoff(t, s, Handoff{Phase: c.phase, Side: c.side, Attempt: "00112233445566ff", From: moveFrom, To: moveTo, Since: time.Now()})
		}
		if got, err := HasAppliedApps(ctx, dir, moveScope); err != nil || got != c.applied {
			t.Errorf("HasAppliedApps with %s %s = %t, %v, want %t", c.phase, c.side, got, err, c.applied)
		}
	}
}

func TestHandoffClosedAnswers(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		phase  HandoffPhase
		side   HandoffSide
		closed bool
	}{
		{"", "", false}, {HandoffStopping, HandoffSource, true}, {HandoffParked, HandoffSource, true},
		{HandoffMoved, HandoffSource, true}, {HandoffCleared, HandoffSource, false}, {HandoffParked, HandoffTarget, false},
		{HandoffRestoring, HandoffSource, false}, {HandoffArrived, HandoffTarget, false},
	} {
		s, dir, _ := handoffStore(t, "web")
		if c.phase != "" {
			setHandoff(t, s, Handoff{Phase: c.phase, Side: c.side, Attempt: "00112233445566ff", From: moveFrom, To: moveTo, Since: time.Now()})
		}
		if got, err := HandoffClosed(ctx, dir, moveScope); err != nil || got != c.closed {
			t.Errorf("HandoffClosed with %s %s = %t, %v, want %t", c.phase, c.side, got, err, c.closed)
		}
	}
}

var errStopSwap = errors.New("stopped here")

// readAttempt reads the handoff attempt of the database at path without changing it.
func readAttempt(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "immutable=1"}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var attempt string
	if err := db.QueryRow(`SELECT attempt FROM handoff`).Scan(&attempt); err != nil {
		t.Fatal(err)
	}
	return attempt
}

func storeAttempt(t *testing.T, dir, key string) string {
	t.Helper()
	s, err := Open(dir, key, moveScope.Environment)
	if err != nil {
		t.Fatalf("open after the swap stopped: %v", err)
	}
	defer s.Close()
	h, ok, err := s.Handoff(t.Context())
	if err != nil || !ok {
		t.Fatalf("handoff after the swap stopped = %t, %v", ok, err)
	}
	return h.Attempt
}

func TestSwapCopyKillPoints(t *testing.T) {
	ctx := context.Background()
	for stop := 1; stop <= 5; stop++ {
		t.Run("stop after step "+string(rune('0'+stop)), func(t *testing.T) {
			old, oldHandoff, key := parkedSource(t)
			dir := filepath.Dir(old.keyFile)
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}
			other, otherHandoff, _ := parkedSource(t)
			next := filepath.Join(dir, "state.db.next")
			if _, err := other.Snapshot(ctx, next); err != nil {
				t.Fatal(err)
			}
			discarded := filepath.Join(dir, "state.db.moved-"+oldHandoff.Attempt)

			swapStep = func(step int) error {
				if step == stop {
					return errStopSwap
				}
				return nil
			}
			err := SwapCopy(ctx, dir, next, discarded)
			swapStep = nil
			if !errors.Is(err, errStopSwap) {
				t.Fatalf("swap = %v, want the stop after step %d", err, stop)
			}
			want := oldHandoff.Attempt
			if stop == 5 {
				want = otherHandoff.Attempt
			}
			if got := storeAttempt(t, dir, key); got != want {
				t.Fatalf("state.db answers attempt %s after a stop at step %d, want %s", got, stop, want)
			}
			if _, err := os.Lstat(discarded); err == nil {
				checkDiscarded(t, discarded, oldHandoff.Attempt)
			}

			if err := SwapCopy(ctx, dir, next, discarded); err != nil {
				t.Fatalf("re-run after a stop at step %d: %v", stop, err)
			}
			if got := storeAttempt(t, dir, key); got != otherHandoff.Attempt {
				t.Fatalf("state.db answers %s after the re-run, want %s", got, otherHandoff.Attempt)
			}
			checkDiscarded(t, discarded, oldHandoff.Attempt)
			for _, gone := range []string{next, discarded + ".part"} {
				if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("%s is left after the swap: %v", filepath.Base(gone), err)
				}
			}
		})
	}
}

func checkDiscarded(t *testing.T, path, attempt string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st := info.Sys().(*syscall.Stat_t); st.Nlink != 1 || info.Mode().Perm() != 0600 {
		t.Fatalf("discarded copy has %d links and mode %o, want one link and 0600", st.Nlink, info.Mode().Perm())
	}
	if got := readAttempt(t, path); got != attempt {
		t.Fatalf("discarded copy answers %s, want the old attempt %s", got, attempt)
	}
}

// A swap whose final directory sync failed syncs the directory on its re-run, before it reports the swap done (review F4).
func TestSwapCopySyncsAfterAFailedFinalSync(t *testing.T) {
	ctx := context.Background()
	old, _, _ := parkedSource(t)
	dir := filepath.Dir(old.keyFile)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	other, _, _ := parkedSource(t)
	next := filepath.Join(dir, "state.db.next")
	if _, err := other.Snapshot(ctx, next); err != nil {
		t.Fatal(err)
	}
	discarded := filepath.Join(dir, "state.db.discarded")
	var synced []string
	failed := false
	swapSyncDir = func(d string) error {
		synced = append(synced, d)
		if !failed {
			failed = true
			return errStopSwap
		}
		return nil
	}
	defer func() { swapSyncDir = syncDir }()
	if err := SwapCopy(ctx, dir, next, discarded); !errors.Is(err, errStopSwap) {
		t.Fatalf("swap with a failing final sync = %v", err)
	}
	if _, err := os.Lstat(next); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("next is still in place after the rename: %v", err)
	}
	synced = nil
	if err := SwapCopy(ctx, dir, next, discarded); err != nil {
		t.Fatalf("re-run after the failed sync: %v", err)
	}
	if !slices.Equal(synced, []string{dir}) {
		t.Fatalf("the re-run synced %v, want the directory once", synced)
	}
}

// PublishCopy puts an adopted copy in place as state.db only where there is none, and reports success only after the
// directory is synced; a re-run after a failed sync syncs again (review S6-F4).
func TestPublishCopy(t *testing.T) {
	setup := func(t *testing.T, names ...string) (string, string) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "state")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return dir, filepath.Join(dir, "state.db.part")
	}
	var synced []string
	fail := 0
	publishSyncDir = func(d string) error {
		synced = append(synced, d)
		if fail > 0 {
			fail--
			return errStopSwap
		}
		return nil
	}
	defer func() { publishSyncDir = syncDir }()
	read := func(t *testing.T, path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	t.Run("publishes", func(t *testing.T) {
		dir, part := setup(t, "state.db.part")
		synced = nil
		if err := PublishCopy(dir, part); err != nil {
			t.Fatal(err)
		}
		if got := read(t, filepath.Join(dir, "state.db")); got != "state.db.part" || !slices.Equal(synced, []string{dir}) {
			t.Fatalf("state.db holds %q, synced %v", got, synced)
		}
		if _, err := os.Lstat(part); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the copy is still at its staged name: %v", err)
		}
	})
	for _, live := range []string{"state.db", "state.db-wal", "state.db-shm", "state.db-journal"} {
		t.Run("refuses an existing "+live, func(t *testing.T) {
			dir, part := setup(t, "state.db.part", live)
			synced = nil
			if err := PublishCopy(dir, part); !errors.Is(err, ErrStateExists) {
				t.Fatalf("publish = %v, want ErrStateExists", err)
			}
			if read(t, filepath.Join(dir, live)) != live || read(t, part) != "state.db.part" || len(synced) != 0 {
				t.Fatalf("the refusal changed the directory, synced %v", synced)
			}
		})
	}
	t.Run("syncs again after a failed sync", func(t *testing.T) {
		dir, part := setup(t, "state.db.part")
		synced, fail = nil, 1
		if err := PublishCopy(dir, part); !errors.Is(err, errStopSwap) {
			t.Fatalf("publish with a failing sync = %v", err)
		}
		synced = nil
		if err := PublishCopy(dir, part); err != nil || !slices.Equal(synced, []string{dir}) {
			t.Fatalf("re-run after the failed sync: %v, synced %v, want the directory once", err, synced)
		}
		if got := read(t, filepath.Join(dir, "state.db")); got != "state.db.part" {
			t.Fatalf("state.db holds %q", got)
		}
	})
	t.Run("refuses a missing copy", func(t *testing.T) {
		dir, part := setup(t)
		synced = nil
		if err := PublishCopy(dir, part); !errors.Is(err, os.ErrNotExist) || len(synced) != 0 {
			t.Fatalf("publish without a copy = %v, synced %v", err, synced)
		}
	})
	// A swap whose final directory sync failed restarted the agent on its way out, so the store is open when the
	// retry acknowledges the installed copy: that only syncs the directory and needs no lock (review S6-F9).
	t.Run("acknowledges an installed copy while its store is open", func(t *testing.T) {
		s, _, _ := parkedSource(t)
		dir := filepath.Dir(s.keyFile)
		synced = nil
		if err := PublishCopy(dir, filepath.Join(dir, "state.db.part")); err != nil || !slices.Equal(synced, []string{dir}) {
			t.Fatalf("acknowledge with the store open = %v, synced %v, want the directory once", err, synced)
		}
	})
	// A new copy is still published only under the owner lock.
	t.Run("refuses a new copy while a store is open", func(t *testing.T) {
		s, _, _ := parkedSource(t)
		dir := filepath.Dir(s.keyFile)
		part := filepath.Join(dir, "state.db.part")
		if err := os.WriteFile(part, []byte("a new copy"), 0600); err != nil {
			t.Fatal(err)
		}
		synced = nil
		if err := PublishCopy(dir, part); err == nil || errors.Is(err, ErrStateExists) || len(synced) != 0 {
			t.Fatalf("publish with the store open = %v, synced %v, want the lock refusal", err, synced)
		}
		if read(t, part) != "a new copy" {
			t.Fatal("the copy was moved")
		}
	})
}
