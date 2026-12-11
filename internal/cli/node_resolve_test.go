package cli

import (
	"bytes"
	"net/netip"
	"testing"

	"kedgr/internal/engine"
)

func TestNodeResolveArgs(t *testing.T) {
	for _, bad := range [][]string{
		nil,
		{"BAD"},
		{"api1", "not-an-ip"},
		{"api1", "0.0.0.0"},
		{"api1", "10.0.0.1", "extra"},
	} {
		var out, errout bytes.Buffer
		if code := Run(append([]string{"agent", "node-resolve"}, bad...), &out, &errout); code != 2 || out.Len() != 0 {
			t.Fatalf("args %v: code=%d out=%q err=%q, want 2", bad, code, &out, &errout)
		}
	}
}

func TestResolveNodeForLeave(t *testing.T) {
	const (
		pgID   = "nodepg0000000000000000001"
		api1ID = "nodeapi100000000000000001"
		api2ID = "nodeapi200000000000000002"
	)
	addr1 := netip.MustParseAddr("172.31.250.11")
	pgNode := engine.Node{ID: pgID, Hostname: "pg", Role: "manager", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "pg"}}

	t.Run("resolves unlabeled node by hostname and correlates registration", func(t *testing.T) {
		nodes := []engine.Node{pgNode, {ID: api1ID, Hostname: "api1", Role: "worker", State: "down", Availability: "drain"}}
		remotes := []engine.Remote{{NodeID: api1ID, Address: netip.AddrPortFrom(addr1, 7711)}}
		got := resolveNodeForLeave("api1", addr1, true, pgID, "pg", nodes, remotes)
		if got.Ambiguous || len(got.Matches) != 1 || got.Matches[0].NodeID != api1ID || !got.Matches[0].InSwarm || !got.Matches[0].Registered {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("colliding Swarm hostnames report ambiguous", func(t *testing.T) {
		nodes := []engine.Node{
			pgNode,
			{ID: api1ID, Hostname: "api1", Role: "worker", State: "ready"},
			{ID: api2ID, Hostname: "api1", Role: "worker", State: "down"},
		}
		got := resolveNodeForLeave("api1", addr1, true, pgID, "pg", nodes, nil)
		if !got.Ambiguous || len(got.Matches) != 2 {
			t.Fatalf("got = %+v, want ambiguous with 2 matches", got)
		}
	})

	t.Run("registration-only match after Swarm removal", func(t *testing.T) {
		remotes := []engine.Remote{{NodeID: api1ID, Address: netip.AddrPortFrom(addr1, 7711)}}
		got := resolveNodeForLeave("api1", addr1, true, pgID, "pg", []engine.Node{pgNode}, remotes)
		if got.Ambiguous || len(got.Matches) != 1 || got.Matches[0].NodeID != api1ID || got.Matches[0].InSwarm || !got.Matches[0].Registered {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("multiple registrations at same address report ambiguous", func(t *testing.T) {
		remotes := []engine.Remote{
			{NodeID: api1ID, Address: netip.AddrPortFrom(addr1, 7711)},
			{NodeID: api2ID, Address: netip.AddrPortFrom(addr1, 7711)},
		}
		got := resolveNodeForLeave("api1", addr1, true, pgID, "pg", []engine.Node{pgNode}, remotes)
		if !got.Ambiguous || len(got.Matches) != 2 {
			t.Fatalf("got = %+v, want ambiguous with 2 matches", got)
		}
	})

	t.Run("zero matches returns empty non-nil slice", func(t *testing.T) {
		got := resolveNodeForLeave("api1", addr1, true, pgID, "pg", []engine.Node{pgNode}, nil)
		if got.Ambiguous || got.Matches == nil || len(got.Matches) != 0 {
			t.Fatalf("got = %+v, want empty non-nil matches", got)
		}
	})
}
