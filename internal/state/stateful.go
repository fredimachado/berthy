package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// releaseStatefulCompose reports whether a stored release manifest makes app a stateful Compose app: apps.<app>.kind is
// "compose" and apps.<app>.stateful is true. It reads only those two keys, so a manifest that today's validation would
// refuse still answers. An image app carrying stateful: true, which validation accepts (internal/manifest/check.go), is
// not a stateful Compose app.
func releaseStatefulCompose(manifest []byte, app string) (bool, error) {
	var m struct {
		Apps map[string]struct {
			Kind     string `json:"kind"`
			Stateful bool   `json:"stateful"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		return false, err
	}
	a := m.Apps[app]
	return a.Kind == "compose" && a.Stateful, nil
}

// designateTx records app's stateful designation when manifest, the release being applied, makes it a stateful Compose
// app. Only ClearStateful removes a designation.
func designateTx(ctx context.Context, tx *sql.Tx, env, app string, manifest []byte) error {
	designated, err := releaseStatefulCompose(manifest, app)
	if err != nil || !designated {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO stateful_apps(environment,app) VALUES(?,?) ON CONFLICT DO NOTHING`, env, app)
	return err
}

// schema24 creates stateful_apps and designates every app whose applied release makes it a stateful Compose app.
// Releases that are only retained in history designate nothing. The INSERT ignores conflicts, so a repeated upgrade is
// harmless. A stored manifest that does not decode fails the upgrade: protection is never dropped silently.
func schema24(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS stateful_apps (environment TEXT NOT NULL, app TEXT NOT NULL, PRIMARY KEY(environment, app))`); err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT a.environment, a.app, r.manifest FROM applied a JOIN releases r ON r.id = a.release_id`)
	if err != nil {
		return err
	}
	type designation struct{ env, app string }
	var seed []designation
	for rows.Next() {
		var d designation
		var manifest []byte
		if err = rows.Scan(&d.env, &d.app, &manifest); err != nil {
			break
		}
		var designated bool
		if designated, err = releaseStatefulCompose(manifest, d.app); err != nil {
			break
		}
		if designated {
			seed = append(seed, d)
		}
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, d := range seed {
		if _, err = tx.Exec(`INSERT INTO stateful_apps(environment,app) VALUES(?,?) ON CONFLICT DO NOTHING`, d.env, d.app); err != nil {
			return err
		}
	}
	return nil
}

// IsStateful reports whether the environment holds app's stateful designation.
func (s *Store) IsStateful(ctx context.Context, app string) (bool, error) {
	var n int
	err := s.queryRow(ctx, `SELECT count(*) FROM stateful_apps WHERE environment=? AND app=?`, s.env, app).Scan(&n)
	return n != 0, err
}

// ClearStateful removes app's stateful designation and audits it as stateful_clear:<app>. cleared is false, with no audit
// row, when there was none. It refuses with ErrConflict while the environment is locked.
func (s *Store) ClearStateful(ctx context.Context, actor Actor, app string) (cleared bool, err error) {
	if actor.ID == "" {
		return false, errors.New("actor required")
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err = s.checkNoLock(ctx, tx); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM stateful_apps WHERE environment=? AND app=?`, s.env, app)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected() //nolint:errcheck // The SQLite driver returns a stored row count with no error.
	if n == 1 {
		if err = auditTx(ctx, tx, s.env, "", Admission{ActorID: actor.ID, ActorName: actor.Name, Remote: actor.Remote, Kind: "stateful_clear:" + app}, "succeeded"); err != nil {
			return false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return n == 1, nil
}
