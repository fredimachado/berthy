package state

import (
	"context"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"
)

func TestCopyTestDatabaseRefusesSymlinks(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(dir, alias); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("cannot create a symlink: %v", err)
		}
		t.Fatal(err)
	}
	if err := CopyTestDatabase(alias); err == nil {
		t.Fatal("copied into a symlinked directory")
	}

	path := filepath.Join(dir, "state.db")
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("symlinked directory was modified: %v", err)
	}
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("preserve the target"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := CopyTestDatabase(dir); err == nil {
		t.Fatal("copied through a database symlink")
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "preserve the target" {
		t.Fatalf("symlink target was modified: %q, %v", got, err)
	}
}

func TestOpenSynchronous(t *testing.T) {
	for _, tc := range []struct {
		name string
		open func(string, string, string) (*Store, error)
		want int
	}{
		{"Open", Open, 2},
		{"OpenForTest", OpenForTest, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			key := filepath.Join(dir, "key")
			if err := os.WriteFile(key, make([]byte, 32), 0600); err != nil {
				t.Fatal(err)
			}
			// Exercise both durability modes on their first open.
			AllowFreshDatabase(t, dir)
			s, err := tc.open(dir, key, "test")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })

			var got int
			if err := s.db.QueryRow("PRAGMA synchronous").Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("PRAGMA synchronous = %d, want %d", got, tc.want)
			}
			var journal string
			if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil {
				t.Fatal(err)
			}
			if journal != "wal" {
				t.Errorf("PRAGMA journal_mode = %q, want wal", journal)
			}
		})
	}
}

var cancelPragmaQueries sync.Map

var registerCancelPragmaQuery = sync.OnceValue(func() error {
	return sqlite.RegisterScalarFunction("state_test_cancel_pragma_query", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		cancel, ok := cancelPragmaQueries.Load(args[0].(string))
		if !ok {
			return nil, errors.New("missing cancellation fixture")
		}
		cancel.(context.CancelFunc)()
		return int64(1), nil
	})
})

func TestOpenPragmasAfterCancellation(t *testing.T) {
	if err := registerCancelPragmaQuery(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := CopyTestDatabase(dir); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenForTest(dir, key, "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	watchdog, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	ctx, cancel := context.WithCancel(watchdog)
	defer cancel()
	cancelPragmaQueries.Store(dir, cancel)
	t.Cleanup(func() { cancelPragmaQueries.Delete(dir) })

	// The scalar function cancels from inside the running statement. The CTE
	// keeps SQLite stepping until the driver's cancellation goroutine interrupts it.
	_, err = s.db.ExecContext(ctx, `
		WITH RECURSIVE count(x) AS (
			SELECT state_test_cancel_pragma_query(?)
			UNION ALL SELECT x+1 FROM count WHERE x < 10000000
		) SELECT max(x) FROM count`, dir)
	if !errors.Is(err, context.Canceled) || watchdog.Err() != nil {
		t.Fatalf("running statement returned %v, want context.Canceled from SQLite callback", err)
	}
	if got := s.db.Stats().OpenConnections; got != 0 {
		t.Fatalf("pool after cancellation has %d open connections, want 0", got)
	}

	for _, pragma := range []struct {
		name string
		want int
	}{
		{"foreign_keys", 1},
		{"busy_timeout", 5000},
		{"synchronous", 0},
	} {
		var got int
		if err := s.db.QueryRow("PRAGMA " + pragma.name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		t.Logf("PRAGMA %s = %d", pragma.name, got)
		if got != pragma.want {
			t.Errorf("PRAGMA %s = %d, want %d", pragma.name, got, pragma.want)
		}
	}
}
