package state

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
)

func stateColumns(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT m.name, c.name
		FROM sqlite_master AS m JOIN pragma_table_info(m.name) AS c
		WHERE m.type='table' AND m.name NOT LIKE 'sqlite_%'
		ORDER BY m.name, c.name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, table+"."+column)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return columns
}

func TestFreshAndUpgradedStateHaveTheSameColumns(t *testing.T) {
	fresh, _, _ := testStore(t)
	dir, keyFile := frozenState(t, "testdata/schema-v20.sql")
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	var version int
	err = db.QueryRowContext(t.Context(), `PRAGMA user_version`).Scan(&version)
	if closeErr := db.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || version != schemaVersion-1 {
		t.Fatalf("predecessor schema = %d, error %v, want %d", version, err, schemaVersion-1)
	}
	upgraded, err := Open(dir, keyFile, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	for name, store := range map[string]*Store{"fresh": fresh, "upgraded": upgraded} {
		if version, err := store.SchemaVersion(t.Context()); err != nil || version != schemaVersion {
			t.Fatalf("%s schema = %d, error %v, want %d", name, version, err, schemaVersion)
		}
	}
	freshColumns, upgradedColumns := stateColumns(t, fresh.db), stateColumns(t, upgraded.db)
	for _, column := range freshColumns {
		if !slices.Contains(upgradedColumns, column) {
			t.Errorf("upgraded state missing column %s", column)
		}
	}
	for _, column := range upgradedColumns {
		if !slices.Contains(freshColumns, column) {
			t.Errorf("upgraded state has extra column %s", column)
		}
	}
}
