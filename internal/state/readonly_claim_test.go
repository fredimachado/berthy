//go:build linux

package state

import (
	"database/sql"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// dirContents maps each file name in dir to its bytes.
func dirContents(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = string(b)
	}
	return files
}

// TestImmutableReadsACleanlyClosedWALDatabase checks the SQLite behaviour openReadOnly relies on: a WAL database whose last
// connection closed cleanly has no -wal or -shm, and immutable=1 reads it without creating or changing any file.
func TestImmutableReadsACleanlyClosedWALDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE t (v TEXT); INSERT INTO t VALUES ('committed')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before := dirContents(t, dir)
	if len(before) != 1 {
		t.Fatalf("a cleanly closed WAL database left %d files, want state.db alone", len(before))
	}
	if header := before["state.db"]; header[18] != 2 || header[19] != 2 {
		t.Fatalf("header read/write versions = %d/%d, want WAL (2/2)", header[18], header[19])
	}

	uri := url.URL{Scheme: "file", Path: path, RawQuery: "immutable=1"}
	ro, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	var v string
	if err := ro.QueryRow(`SELECT v FROM t`).Scan(&v); err != nil || v != "committed" {
		t.Fatalf("immutable read = %q, %v", v, err)
	}
	if _, err := ro.Exec(`INSERT INTO t VALUES ('refused')`); err == nil {
		t.Fatal("immutable connection accepted a write")
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	if after := dirContents(t, dir); !maps.Equal(before, after) {
		t.Fatalf("immutable read changed the directory: %d files before, %d after", len(before), len(after))
	}
}
