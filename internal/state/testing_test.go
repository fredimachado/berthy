package state

import (
	"os"
	"path/filepath"
	"testing"
)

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
