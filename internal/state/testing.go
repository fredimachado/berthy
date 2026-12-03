package state

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// OpenForTest opens a disposable state store without durable SQLite flushes.
// It is for tests only.
func OpenForTest(stateDir, keyFile, environment string) (*Store, error) {
	return open(stateDir, keyFile, environment, "OFF")
}

// FailRotationCommitForTest makes the store's key rotations report err after their transaction committed, as a commit whose
// answer was lost would. It is for tests only.
func (s *Store) FailRotationCommitForTest(err error) {
	s.commitRotation = func(tx *sql.Tx) error {
		if cerr := tx.Commit(); cerr != nil {
			return cerr
		}
		return err
	}
}

var testDatabase = sync.OnceValues(buildTestDatabase)

// CopyTestDatabase creates an empty, migrated state.db for the all-zero fixture key.
// The test owns dir and opens its copy with the required durability mode.
func CopyTestDatabase(dir string) error {
	if err := checkDir(dir); err != nil {
		return err
	}
	contents, err := testDatabase()
	if err != nil {
		return err
	}
	return writeTestDatabase(filepath.Join(dir, "state.db"), contents)
}

func buildTestDatabase() (_ []byte, err error) {
	dir, err := os.MkdirTemp("", "berthy-state-template-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()

	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, make([]byte, 32), 0600); err != nil {
		return nil, err
	}
	store, err := Open(dir, key, "test")
	if err != nil {
		return nil, err
	}
	if err := store.Close(); err != nil {
		return nil, err
	}
	contents, err := os.ReadFile(filepath.Join(dir, "state.db"))
	if err != nil {
		return nil, err
	}

	// Check the copy before an ordinary opener can migrate it.
	path := filepath.Join(dir, "copy.db")
	if err := writeTestDatabase(path, contents); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	var version int
	queryErr := db.QueryRow("PRAGMA user_version").Scan(&version)
	if err := errors.Join(queryErr, db.Close()); err != nil {
		return nil, err
	}
	if version != schemaVersion {
		return nil, fmt.Errorf("test database template schema version %d, want %d", version, schemaVersion)
	}
	return contents, nil
}

func writeTestDatabase(path string, contents []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(contents)
	if err := errors.Join(err, f.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}
