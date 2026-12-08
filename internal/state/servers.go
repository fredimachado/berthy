package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"kedgr/internal/listenaddr"
	"kedgr/internal/nodeproto"
)

// ClusterProject and ClusterEnvironment are the owner of the agent's cluster store, its server state.
const (
	ClusterProject     = "(cluster)"
	ClusterEnvironment = "cluster"
)

// ServerRegistration is one row of servers, without its token.
type ServerRegistration struct {
	NodeID     string
	Address    netip.AddrPort
	Digest     string
	Registered time.Time
}

// RegisteredServer is a registration with its token, unsealed.
type RegisteredServer struct {
	ServerRegistration
	Token []byte
}

// ValidNodeID reports whether id is a Swarm node ID: 25 lowercase letters or digits.
func ValidNodeID(id string) bool {
	if len(id) != 25 {
		return false
	}
	for _, c := range []byte(id) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') {
			return false
		}
	}
	return true
}

// ValidServerAddress reports whether a is an address PutServer stores and the readers accept: one the agent could listen
// on (listenaddr.Check: a loopback, private or VPN address, neither unspecified nor multicast, with a port), whose text
// fits the table's 64 bytes. It is the one rule for writing and reading; SQLite cannot check the address itself.
func ValidServerAddress(a netip.AddrPort) bool {
	return a.IsValid() && listenaddr.Check(a.String()) == nil && len(a.String()) <= 64
}

// errInvalidServer is a registration PutServer refuses before writing.
var errInvalidServer = errors.New("invalid server registration")

// PutServer registers the server with the Swarm node ID nodeID at address, with its node token, sealed. A server already
// registered gets the new address and token, which rotates the token. Only the cluster store registers servers: the
// store must be claimed by ClusterProject/ClusterEnvironment, which the same transaction checks before the write.
func (s *Store) PutServer(ctx context.Context, nodeID string, address netip.AddrPort, token []byte) error {
	if s.env != ClusterEnvironment {
		return errors.New("only the cluster state registers servers")
	}
	if !ValidNodeID(nodeID) || !ValidServerAddress(address) || len(token) == 0 {
		return errInvalidServer
	}
	sealed, err := s.sealFor("", serverTokenRecord(nodeID), token)
	if err != nil {
		return err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkOwner(ctx, tx, ClusterProject, ClusterEnvironment); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO servers(node_id,address,token_sealed,token_digest,registered) VALUES(?,?,?,?,?)
		ON CONFLICT(node_id) DO UPDATE SET address=excluded.address,token_sealed=excluded.token_sealed,token_digest=excluded.token_digest,registered=excluded.registered`,
		nodeID, address.String(), sealed, nodeproto.TokenDigest(token), time.Now().UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

// Servers lists the registered servers by node ID, without their tokens.
func (s *Store) Servers(ctx context.Context) ([]ServerRegistration, error) {
	rows, err := s.query(ctx, `SELECT node_id,address,token_digest,registered FROM servers ORDER BY node_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServerRegistration{}
	for rows.Next() {
		r, _, err := scanServer(rows.Scan, false)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ServerToken is the token of the server registered as nodeID, unsealed; sql.ErrNoRows when none is.
func (s *Store) ServerToken(ctx context.Context, nodeID string) ([]byte, error) {
	var sealed []byte
	if err := s.queryRow(ctx, `SELECT token_sealed FROM servers WHERE node_id=?`, nodeID).Scan(&sealed); err != nil {
		return nil, err
	}
	return s.openFor("", serverTokenRecord(nodeID), sealed)
}

// DeleteServer removes the server registered as nodeID; sql.ErrNoRows when none is.
func (s *Store) DeleteServer(ctx context.Context, nodeID string) error {
	res, err := s.exec(ctx, `DELETE FROM servers WHERE node_id=?`, nodeID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		err = sql.ErrNoRows
	}
	return err
}

// scanServer scans node_id, address, token_digest and registered, and token_sealed after them when sealed is true.
func scanServer(scan func(...any) error, sealed bool) (ServerRegistration, []byte, error) {
	var r ServerRegistration
	var address string
	var registered int64
	var token []byte
	dest := []any{&r.NodeID, &address, &r.Digest, &registered}
	if sealed {
		dest = append(dest, &token)
	}
	if err := scan(dest...); err != nil {
		return ServerRegistration{}, nil, err
	}
	// The address passes the rule registration applies, which SQLite cannot check: the agent dials it.
	a, err := netip.ParseAddrPort(address)
	if err != nil || !ValidServerAddress(a) {
		return ServerRegistration{}, nil, fmt.Errorf("server %s: invalid address", r.NodeID)
	}
	r.Address, r.Registered = a, time.UnixMilli(registered)
	return r, token, nil
}
