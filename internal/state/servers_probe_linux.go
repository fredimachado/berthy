package state

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"

	"kedgr/internal/nodeproto"
	"kedgr/internal/scope"
)

// clusterOwner is the owner of the cluster store, which the read-only readers check before they read.
var clusterOwner = scope.ID{Project: ClusterProject, Environment: ClusterEnvironment}

// ServerDigest reads the token digest of the server registered as nodeID without opening an owning Store, so it works
// while the agent runs. ok is false when the server is absent, or the state predates the servers table.
func ServerDigest(ctx context.Context, stateDir, nodeID string) (digest string, ok bool, err error) {
	err = readHostedState(ctx, stateDir, clusterOwner, func(tx *sql.Tx) error {
		if has, err := hasServersTable(ctx, tx); err != nil || !has {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT token_digest FROM servers WHERE node_id=?`, nodeID).Scan(&digest)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		ok = err == nil
		return err
	})
	if err != nil {
		return "", false, err
	}
	return digest, ok, nil
}

// ReadRegisteredServers reads every registered server, by node ID, and unseals its token with key, without opening an
// owning Store, so it works while the agent runs. key is the raw state key the caller read with ReadSettledKey.
func ReadRegisteredServers(ctx context.Context, stateDir string, key []byte) ([]RegisteredServer, error) {
	k, err := newStateKey(key)
	if err != nil {
		return nil, err
	}
	ring := keyring{current: k}
	out := []RegisteredServer{}
	err = readHostedState(ctx, stateDir, clusterOwner, func(tx *sql.Tx) error {
		if has, err := hasServersTable(ctx, tx); err != nil || !has {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT node_id,address,token_digest,registered,token_sealed FROM servers ORDER BY node_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, sealed, err := scanServer(rows.Scan, true)
			if err != nil {
				return err
			}
			token, err := openWith(ring, "", serverTokenRecord(r.NodeID), sealed)
			if err != nil {
				return err
			}
			// The node checks the token against the digest its node.json holds, which registration printed from this row.
			if subtle.ConstantTimeCompare([]byte(nodeproto.TokenDigest(token)), []byte(r.Digest)) != 1 {
				clear(token)
				return fmt.Errorf("server %s: token does not match its digest", r.NodeID)
			}
			out = append(out, RegisteredServer{ServerRegistration: r, Token: token})
		}
		return rows.Err()
	})
	if err != nil {
		for _, s := range out {
			clear(s.Token)
		}
		return nil, err
	}
	return out, nil
}

// hasServersTable reports whether the state has the servers table: a state from before schema 28 has none until its
// agent opens it.
func hasServersTable(ctx context.Context, tx *sql.Tx) (bool, error) {
	var tables int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='servers'`).Scan(&tables)
	return tables == 1, err
}
