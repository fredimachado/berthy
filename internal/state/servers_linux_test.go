//go:build linux

package state

import (
	"bytes"
	"errors"
	"net/netip"
	"os"
	"testing"

	"kedgr/internal/nodeproto"
)

// A row whose token does not match its stored digest fails ReadRegisteredServers whole: no partial list, no token.
func TestReadRegisteredServersRefusesAMismatchedDigest(t *testing.T) {
	ctx := t.Context()
	s, dir, keyFile := testStoreEnv(t, ClusterEnvironment)
	if err := s.Claim(ctx, ClusterProject); err != nil {
		t.Fatal(err)
	}
	if err := s.PutServer(ctx, checkNodeID, netip.MustParseAddrPort("10.0.0.5:7711"), []byte("first token")); err != nil {
		t.Fatal(err)
	}
	insertServer(t, s, "zyxwvutsrqponmlkjihgfedcb", "10.0.0.6:7711", []byte("second token"), nodeproto.TokenDigest([]byte("another token")))
	key, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if servers, err := ReadRegisteredServers(ctx, dir, key); err == nil || servers != nil {
		t.Fatalf("ReadRegisteredServers = %+v, %v, want an error and nothing", servers, err)
	}
}

// While an owning Store holds the cluster state, ServerDigest reads one registration's digest, and ReadRegisteredServers
// every registration with its token unsealed. Neither reads a state another owner holds.
func TestReadOnlyServerReadersWorkWhileOwned(t *testing.T) {
	ctx := t.Context()
	s, dir, keyFile := testStoreEnv(t, ClusterEnvironment)
	if err := s.Claim(ctx, ClusterProject); err != nil {
		t.Fatal(err)
	}
	other := "zyxwvutsrqponmlkjihgfedcb"
	tokens := map[string][]byte{checkNodeID: []byte("first token"), other: []byte("second token")}
	for id, token := range tokens {
		if err := s.PutServer(ctx, id, netip.MustParseAddrPort("10.0.0.5:7711"), token); err != nil {
			t.Fatal(err)
		}
	}
	digest, ok, err := ServerDigest(ctx, dir, checkNodeID)
	if err != nil || !ok || digest != nodeproto.TokenDigest(tokens[checkNodeID]) {
		t.Fatalf("ServerDigest = %q, %t, %v", digest, ok, err)
	}
	if digest, ok, err := ServerDigest(ctx, dir, "0000000000000000000000000"); err != nil || ok || digest != "" {
		t.Fatalf("ServerDigest of an absent server = %q, %t, %v", digest, ok, err)
	}
	key, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	servers, err := ReadRegisteredServers(ctx, dir, key)
	if err != nil || len(servers) != 2 {
		t.Fatalf("ReadRegisteredServers = %+v, %v", servers, err)
	}
	for i, id := range []string{checkNodeID, other} {
		if servers[i].NodeID != id || !bytes.Equal(servers[i].Token, tokens[id]) || servers[i].Digest != nodeproto.TokenDigest(tokens[id]) ||
			servers[i].Address.String() != "10.0.0.5:7711" {
			t.Errorf("server %d = %+v, want %s", i, servers[i], id)
		}
	}

	env, envDir, envKey := testStoreEnv(t, "dev")
	if err := env.Claim(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	var owner *OwnerError
	if _, _, err := ServerDigest(ctx, envDir, checkNodeID); !errors.As(err, &owner) {
		t.Fatalf("ServerDigest of an environment's state: %v", err)
	}
	key, err = os.ReadFile(envKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRegisteredServers(ctx, envDir, key); !errors.As(err, &owner) {
		t.Fatalf("ReadRegisteredServers of an environment's state: %v", err)
	}
}
