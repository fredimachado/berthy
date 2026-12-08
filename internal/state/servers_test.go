package state

import (
	"bytes"
	"database/sql"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"kedgr/internal/nodeproto"
)

const (
	checkNodeID = "abcdefghijklmnopqrstuvwxy"
	checkDigest = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
)

// serverRow is a legal row of servers, which each case below changes in one column.
var serverRow = handoffRow{"node_id": checkNodeID, "address": "10.0.0.5:7711", "token_sealed": []byte{1},
	"token_digest": checkDigest, "registered": int64(1)}

// checkServerRows inserts the legal row and refuses every illegal one, each in a transaction it rolls back. Each case breaks
// one CHECK clause.
func checkServerRows(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	try := func(row handoffRow) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback() //nolint:errcheck // The insert's error is the result; nothing is kept.
		return insertHandoffRow(ctx, tx, "servers", row)
	}
	if err := try(serverRow); err != nil {
		t.Fatalf("legal row: %v", err)
	}
	for name, change := range map[string]handoffRow{
		"a 24-character node ID":                              {"node_id": checkNodeID[:24]},
		"an uppercase node ID":                                {"node_id": strings.ToUpper(checkNodeID)},
		"a node ID of 24 characters and a NUL":                {"node_id": checkNodeID[:24] + "\x00"},
		"a node ID of 25 characters, a NUL and one more byte": {"node_id": checkNodeID + "\x00x"},
		"an integer node ID":                                  {"node_id": int64(1234567890123456789)},
		"an empty address":                                    {"address": ""},
		"an address with a NUL":                               {"address": "10.0.0.5:7711\x00"},
		"a 65-byte address":                                   {"address": strings.Repeat("1", 65)},
		"an empty sealed token":                               {"token_sealed": []byte{}},
		"a text sealed token":                                 {"token_sealed": "sealed"},
		"a 63-character digest":                               {"token_digest": checkDigest[:63]},
		"a digest with g":                                     {"token_digest": checkDigest[:63] + "g"},
		"a 64-character digest and a NUL":                     {"token_digest": checkDigest[:63] + "\x00"},
		"registered 0":                                        {"registered": int64(0)},
		"registered as text":                                  {"registered": "x"},
		"registered as a real":                                {"registered": 1.5},
	} {
		if err := try(serverRow.with(change)); !isCheckFailure(err) {
			t.Errorf("%s: error %v, want a CHECK constraint failure", name, err)
		}
	}
}

func TestServersTableRefusesInvalidRows(t *testing.T) {
	s, _, _ := testStore(t)
	checkServerRows(t, s.db)
	fresh, _, _ := testStoreWithSchema(t, "test", true)
	checkServerRows(t, fresh.db)
}

// serversSQL is the table's SQL as sqlite_master holds it.
func serversSQL(t *testing.T, db *sql.DB) string {
	t.Helper()
	var q string
	if err := db.QueryRowContext(t.Context(), `SELECT sql FROM sqlite_master WHERE type='table' AND name='servers'`).Scan(&q); err != nil {
		t.Fatalf("servers table: %v", err)
	}
	return q
}

// A store at the previous schema gains the servers table, with the same SQL as a fresh store's.
func TestServersSchemaStepUpgradesAnExistingStore(t *testing.T) {
	dir, keyFile := frozenState(t, "testdata/schema-v27.sql")
	upgraded, err := Open(dir, keyFile, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if v, err := upgraded.SchemaVersion(t.Context()); err != nil || v != schemaVersion {
		t.Fatalf("schema = %d, %v, want %d", v, err, schemaVersion)
	}
	fresh, _, _ := testStoreWithSchema(t, "test", true)
	if got, want := serversSQL(t, upgraded.db), serversSQL(t, fresh.db); got != want {
		t.Fatalf("upgraded servers table\n%s\nfresh\n%s", got, want)
	}
	checkServerRows(t, upgraded.db)
}

// The predecessor fixture is the schema before the servers table.
func TestTheV27FixtureLoadsAsVersion27(t *testing.T) {
	dir, _ := frozenState(t, "testdata/schema-v27.sql")
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, servers int
	if err := db.QueryRowContext(t.Context(), `PRAGMA user_version`).Scan(&version); err != nil || version != 27 {
		t.Fatalf("schema = %d, %v, want 27", version, err)
	}
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_master WHERE name='servers'`).Scan(&servers); err != nil || servers != 0 {
		t.Fatalf("servers tables = %d, %v, want 0", servers, err)
	}
}

// clusterStore is a store claimed by the cluster's owner, as the agent's cluster store is.
func clusterStore(t *testing.T) *Store {
	t.Helper()
	s, _, _ := testStoreEnv(t, ClusterEnvironment)
	if err := s.Claim(t.Context(), ClusterProject); err != nil {
		t.Fatal(err)
	}
	return s
}

// PutServer writes only to a store the cluster owns: a store whose environment is also named cluster but whose project
// is another, or a store nobody has claimed, gets no registration.
func TestPutServerRequiresTheClusterOwner(t *testing.T) {
	ctx := t.Context()
	address := netip.MustParseAddrPort("10.0.0.5:7711")
	other, _, _ := testStoreEnv(t, ClusterEnvironment)
	if err := other.Claim(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	var owner *OwnerError
	if err := other.PutServer(ctx, checkNodeID, address, []byte("token")); !errors.As(err, &owner) {
		t.Errorf("PutServer in the store of alpha/cluster: %v, want an OwnerError", err)
	}
	unclaimed, _, _ := testStoreEnv(t, ClusterEnvironment)
	if err := unclaimed.PutServer(ctx, checkNodeID, address, []byte("token")); !errors.Is(err, ErrNoOwner) {
		t.Errorf("PutServer in an unclaimed store: %v, want ErrNoOwner", err)
	}
	for name, s := range map[string]*Store{"alpha/cluster": other, "unclaimed": unclaimed} {
		var rows int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM servers`).Scan(&rows); err != nil || rows != 0 {
			t.Errorf("%s: servers rows = %d, %v, want 0", name, rows, err)
		}
	}
}

// insertServer writes a servers row past PutServer's checks, with token sealed as PutServer seals it and digest as given.
func insertServer(t *testing.T, s *Store, nodeID, address string, token []byte, digest string) {
	t.Helper()
	sealed, err := s.sealFor("", serverTokenRecord(nodeID), token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(t.Context(), `INSERT INTO servers(node_id,address,token_sealed,token_digest,registered) VALUES(?,?,?,?,1)`,
		nodeID, address, sealed, digest); err != nil {
		t.Fatal(err)
	}
}

// A stored address that registration would refuse fails the whole read: Servers and ReadRegisteredServers return no
// partial list and no token.
func TestServerReadsRefuseAnAddressRegistrationRefuses(t *testing.T) {
	ctx := t.Context()
	for _, address := range []string{"0.0.0.0:7711", "203.0.113.5:7711", "10.0.0.5:0", "224.0.0.1:7711", "[::]:7711"} {
		s, dir, keyFile := testStoreEnv(t, ClusterEnvironment)
		if err := s.Claim(ctx, ClusterProject); err != nil {
			t.Fatal(err)
		}
		if err := s.PutServer(ctx, checkNodeID, netip.MustParseAddrPort("10.0.0.5:7711"), []byte("first token")); err != nil {
			t.Fatal(err)
		}
		token := []byte("second token")
		insertServer(t, s, "zyxwvutsrqponmlkjihgfedcb", address, token, nodeproto.TokenDigest(token))
		if servers, err := s.Servers(ctx); err == nil || servers != nil {
			t.Errorf("%s: Servers = %+v, %v, want an error and nothing", address, servers, err)
		}
		if runtime.GOOS != "linux" {
			continue
		}
		key, err := os.ReadFile(keyFile)
		if err != nil {
			t.Fatal(err)
		}
		if servers, err := ReadRegisteredServers(ctx, dir, key); err == nil || servers != nil {
			t.Errorf("%s: ReadRegisteredServers = %+v, %v, want an error and nothing", address, servers, err)
		}
	}
}

// PutServer refuses every address the readers refuse, by the same rule, before writing: a refused re-registration leaves
// the existing registration readable and unchanged, with its address, its token and its time.
func TestPutServerRefusesAnAddressTheReadersRefuse(t *testing.T) {
	ctx := t.Context()
	s := clusterStore(t)
	first := []byte("first token")
	if err := s.PutServer(ctx, checkNodeID, netip.MustParseAddrPort("10.0.0.5:7711"), first); err != nil {
		t.Fatal(err)
	}
	before, err := s.Servers(ctx)
	if err != nil || len(before) != 1 {
		t.Fatalf("Servers = %+v, %v", before, err)
	}
	for _, address := range []string{"203.0.113.5:7711", "[2001:db8::1]:7711", "0.0.0.0:7711", "10.0.0.5:0", "224.0.0.1:7711", "[::]:7711"} {
		if err := s.PutServer(ctx, checkNodeID, netip.MustParseAddrPort(address), []byte("second token")); err == nil {
			t.Errorf("%s: registered", address)
		}
		after, err := s.Servers(ctx)
		if err != nil || len(after) != 1 || after[0] != before[0] {
			t.Errorf("%s: Servers = %+v, %v, want %+v", address, after, err, before)
		}
		if token, err := s.ServerToken(ctx, checkNodeID); err != nil || !bytes.Equal(token, first) {
			t.Errorf("%s: ServerToken = %q, %v, want the first token", address, token, err)
		}
	}
}

// PutServer seals the token: the row holds none of its bytes, ServerToken opens it, a second registration replaces the
// token and its digest, and a key rotation reseals it.
func TestPutServerSealsTheToken(t *testing.T) {
	ctx := t.Context()
	s := clusterStore(t)
	address := netip.MustParseAddrPort("10.0.0.5:7711")
	first, second := bytes.Repeat([]byte{0xa1}, 32), bytes.Repeat([]byte{0xb2}, 32)
	if err := s.PutServer(ctx, checkNodeID, address, first); err != nil {
		t.Fatal(err)
	}
	var sealed []byte
	if err := s.db.QueryRowContext(ctx, `SELECT token_sealed FROM servers WHERE node_id=?`, checkNodeID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, first) || bytes.Contains(sealed, first[:8]) {
		t.Fatalf("token_sealed holds the token: %x", sealed)
	}
	if token, err := s.ServerToken(ctx, checkNodeID); err != nil || !bytes.Equal(token, first) {
		t.Fatalf("ServerToken = %x, %v", token, err)
	}
	if err := s.PutServer(ctx, checkNodeID, netip.MustParseAddrPort("10.0.0.6:7712"), second); err != nil {
		t.Fatal(err)
	}
	if token, err := s.ServerToken(ctx, checkNodeID); err != nil || !bytes.Equal(token, second) {
		t.Fatalf("ServerToken after a second registration = %x, %v", token, err)
	}
	// A key rotation reseals the token under the next key.
	if _, err := s.RotateKey(ctx, Actor{ID: "test"}, false); err != nil {
		t.Fatal(err)
	}
	if token, err := s.ServerToken(ctx, checkNodeID); err != nil || !bytes.Equal(token, second) {
		t.Fatalf("ServerToken after a key rotation = %x, %v", token, err)
	}
	servers, err := s.Servers(ctx)
	if err != nil || len(servers) != 1 || servers[0].NodeID != checkNodeID || servers[0].Address.String() != "10.0.0.6:7712" ||
		servers[0].Digest != nodeproto.TokenDigest(second) || servers[0].Registered.IsZero() {
		t.Fatalf("Servers = %+v, %v", servers, err)
	}
}

// PutServer refuses what the table or the agent could not use, before writing; ServerToken and DeleteServer answer
// sql.ErrNoRows for an absent server; only the cluster store registers servers.
func TestServerRegistrationsAreChecked(t *testing.T) {
	ctx := t.Context()
	s := clusterStore(t)
	token := []byte("token")
	address := netip.MustParseAddrPort("10.0.0.5:7711")
	for name, c := range map[string]struct {
		nodeID  string
		address netip.AddrPort
		token   []byte
	}{
		"a short node ID":        {checkNodeID[:24], address, token},
		"an uppercase node ID":   {strings.ToUpper(checkNodeID), address, token},
		"no address":             {checkNodeID, netip.AddrPort{}, token},
		"an unspecified address": {checkNodeID, netip.MustParseAddrPort("0.0.0.0:7711"), token},
		"a multicast address":    {checkNodeID, netip.MustParseAddrPort("224.0.0.1:7711"), token},
		"port 0":                 {checkNodeID, netip.MustParseAddrPort("10.0.0.5:0"), token},
		"an empty token":         {checkNodeID, address, nil},
	} {
		if err := s.PutServer(ctx, c.nodeID, c.address, c.token); err == nil {
			t.Errorf("%s: registered", name)
		}
	}
	if servers, err := s.Servers(ctx); err != nil || len(servers) != 0 {
		t.Fatalf("Servers after refusals = %+v, %v", servers, err)
	}
	if _, err := s.ServerToken(ctx, checkNodeID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("ServerToken of an absent server: %v", err)
	}
	if err := s.DeleteServer(ctx, checkNodeID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("DeleteServer of an absent server: %v", err)
	}
	if err := s.PutServer(ctx, checkNodeID, address, token); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteServer(ctx, checkNodeID); err != nil {
		t.Fatal(err)
	}
	if servers, err := s.Servers(ctx); err != nil || len(servers) != 0 {
		t.Fatalf("Servers after DeleteServer = %+v, %v", servers, err)
	}
	env, _, _ := testStore(t)
	if err := env.PutServer(ctx, checkNodeID, address, token); err == nil {
		t.Fatal("an environment's store registered a server")
	}
}
