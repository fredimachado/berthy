package state_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berthy/internal/state"
)

func TestOpenRefusesFreshTestDatabase(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(dir, key, "test")
	if store != nil {
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err == nil || !strings.Contains(err.Error(), "state.CopyTestDatabase") {
		t.Fatalf("opening a fresh test database returned %v, want an error naming state.CopyTestDatabase", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "state.db")); !os.IsNotExist(err) {
		t.Fatalf("state.db after refusal: %v, want it absent", err)
	}
}
