package state

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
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
