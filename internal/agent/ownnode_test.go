package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/engine"
	"kedgr/internal/logctx"
)

// ownNodeCluster is a manager whose own node has labels at a version. Each update is recorded; the first conflicts
// updates are refused as out of sequence, and a refused update still moves the version, as another writer's would.
type ownNodeCluster struct {
	engine.Cluster
	labels    map[string]string
	version   uint64
	conflicts int
	readErr   error
	updates   []map[string]string
}

func (c *ownNodeCluster) OwnNode(ctx context.Context) (engine.NodeSnapshot, error) {
	if c.readErr != nil {
		return engine.NodeSnapshot{}, c.readErr
	}
	spec, err := json.Marshal(map[string]any{"Name": "", "Labels": c.labels, "Role": "manager", "Availability": "active"})
	if err != nil {
		return engine.NodeSnapshot{}, err
	}
	return engine.NodeSnapshot{ID: "n1", Version: c.version, Spec: spec}, nil
}

func (c *ownNodeCluster) UpdateNode(ctx context.Context, id string, version uint64, spec json.RawMessage) error {
	var s struct {
		Labels       map[string]string
		Role         string
		Availability string
	}
	if err := json.Unmarshal(spec, &s); err != nil {
		return err
	}
	if id != "n1" || version != c.version || s.Role != "manager" || s.Availability != "active" {
		return errors.New("unexpected update")
	}
	c.updates = append(c.updates, s.Labels)
	c.version++
	if c.conflicts > 0 {
		c.conflicts--
		return engine.ErrNodeVersionConflict
	}
	c.labels = s.Labels
	return nil
}

// blockingNodeCluster is an ownNodeCluster that blocks during the read or during the update until its context ends or the
// test releases it.
type blockingNodeCluster struct {
	*ownNodeCluster
	during  string
	release chan struct{}
}

func (c *blockingNodeCluster) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.release:
		return errors.New("released by the test")
	}
}

func (c *blockingNodeCluster) OwnNode(ctx context.Context) (engine.NodeSnapshot, error) {
	if c.during == "read" {
		return engine.NodeSnapshot{}, c.wait(ctx)
	}
	return c.ownNodeCluster.OwnNode(ctx)
}

func (c *blockingNodeCluster) UpdateNode(ctx context.Context, id string, version uint64, spec json.RawMessage) error {
	if c.during == "update" {
		return c.wait(ctx)
	}
	return c.ownNodeCluster.UpdateNode(ctx, id, version, spec)
}

// A manager that never answers holds the agent's start for no longer than ownNodeTimeout, whether the read or the update
// hangs: labeling returns at the deadline and logs its fixed failure text, and the agent goes on starting.
func TestLabelOwnNodeGivesUpAtItsDeadline(t *testing.T) {
	for _, during := range []string{"read", "update"} {
		t.Run(during, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &blockingNodeCluster{ownNodeCluster: &ownNodeCluster{labels: map[string]string{}, version: 1}, during: during, release: make(chan struct{})}
				// The fake is released whatever happens, so a labeling that ignores its deadline fails the test instead of
				// holding it.
				defer close(c.release)
				var out bytes.Buffer
				ctx := logctx.With(t.Context(), slog.New(slog.NewJSONHandler(&out, nil)))
				start := time.Now()
				done := make(chan time.Duration, 1)
				go func() {
					LabelOwnNode(ctx, c, "api1")
					done <- time.Since(start)
				}()
				select {
				case elapsed := <-done:
					if elapsed != ownNodeTimeout {
						t.Errorf("labeling returned after %v, want its deadline %v", elapsed, ownNodeTimeout)
					}
				case <-time.After(2 * ownNodeTimeout):
					t.Errorf("labeling did not return at its deadline %v", ownNodeTimeout)
					return
				}
				var record struct {
					Level, Msg, Server string
				}
				if err := json.Unmarshal(out.Bytes(), &record); err != nil {
					t.Fatalf("log %q: %v", out.String(), err)
				}
				if record.Level != "WARN" || record.Msg != "cannot label the agent's server" || record.Server != "api1" {
					t.Errorf("log %q, want one warning that names the server", out.String())
				}
			})
		})
	}
}

// labelLog runs LabelOwnNode and returns the messages it logged.
func labelLog(t *testing.T, c *ownNodeCluster, name string) []string {
	t.Helper()
	var out bytes.Buffer
	ctx := logctx.With(t.Context(), slog.New(slog.NewJSONHandler(&out, nil)))
	LabelOwnNode(ctx, c, name)
	var messages []string
	for dec := json.NewDecoder(&out); dec.More(); {
		var record map[string]any
		if err := dec.Decode(&record); err != nil {
			t.Fatal(err)
		}
		msg, _ := record["msg"].(string)
		messages = append(messages, msg)
	}
	return messages
}

// The agent's node carries kedgr.server with the agent's server name, the label an OnServer constraint matches. The agent
// owns the label: an absent one is added, a differing one is replaced and logged, and other labels are kept. A version
// conflict is retried once, and a failure is logged without stopping the agent.
func TestAgentLabelsItsOwnNode(t *testing.T) {
	const corrected, failed = "agent server label corrected", "cannot label the agent's server"
	for _, tc := range []struct {
		name      string
		labels    map[string]string
		conflicts int
		readErr   error
		updates   int
		final     string
		logged    []string
	}{
		{"no label", map[string]string{"tier": "api"}, 0, nil, 1, "edge", nil},
		{"no labels at all", nil, 0, nil, 1, "edge", nil},
		{"the same label", map[string]string{"kedgr.server": "edge", "tier": "api"}, 0, nil, 0, "edge", nil},
		{"another label", map[string]string{"kedgr.server": "old", "tier": "api"}, 0, nil, 1, "edge", []string{corrected}},
		{"one version conflict", map[string]string{"tier": "api"}, 1, nil, 2, "edge", nil},
		{"two version conflicts", map[string]string{"tier": "api"}, 2, nil, 2, "", []string{failed}},
		{"no node", map[string]string{"tier": "api"}, 0, errors.New("node is not in a swarm"), 0, "", []string{failed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &ownNodeCluster{labels: maps.Clone(tc.labels), version: 7, conflicts: tc.conflicts, readErr: tc.readErr}
			logged := labelLog(t, c, "edge")
			if len(c.updates) != tc.updates || c.labels["kedgr.server"] != tc.final || !slices.Equal(logged, tc.logged) {
				t.Fatalf("updates %v, labels %v, logged %q; want %d updates, kedgr.server %q, logged %q", c.updates, c.labels, logged, tc.updates, tc.final, tc.logged)
			}
			for _, sent := range c.updates {
				if sent["kedgr.server"] != "edge" || tc.labels["tier"] != "" && sent["tier"] != tc.labels["tier"] {
					t.Fatalf("update sent labels %v", sent)
				}
			}
		})
	}
}
