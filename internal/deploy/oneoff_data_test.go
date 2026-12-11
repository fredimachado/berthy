package deploy

import (
	"context"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/jobs"
	"kedgr/internal/manifest"
	"kedgr/internal/session"
)

// holdingRun is a run fake on a server that holds the volume named held.
type holdingRun struct {
	*runFake
	held string
}

func (r holdingRun) VolumeExists(_ context.Context, name string) (bool, error) {
	return name == r.held, nil
}
func (r holdingRun) CreateVolume(_ context.Context, name string, _ map[string]string) error {
	r.log("create volume " + name)
	return nil
}

// A one-off that mounts its role's volumes keeps the data rules a deploy keeps (F2): in a cluster of two servers, a
// stored release whose data role names no server is refused, and so is a role pinned to b while its volume is on a. A run,
// an image job and a run session each get the refusal before any volume or container is created on either server.
func TestAMountedOneOffKeepsTheDeploysDataRules(t *testing.T) {
	const (
		unpinned = "app web has data and must name its server in a cluster of several servers"
		moved    = "app web keeps its data on server a; moving it to b is not supported. Back up its volumes, remove the app with its volumes, then deploy it on b and restore"
	)
	for _, tc := range []struct {
		name  string
		where *manifest.Placement
		want  string
	}{
		{"an unpinned data role", nil, unpinned},
		{"a role pinned away from its data", onServer("b"), moved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := runManifest("main")
			role := m.Apps["web"].Roles["main"]
			role.Placement, role.Volumes = tc.where, []string{"data:/data"}
			m.Apps["web"].Roles["main"] = role
			c, fa, _ := runFixture(t, m)
			fb := newRunFake()
			c.Engine = listedRun{fa, []engine.Node{
				readyNode("n1", "host-a", map[string]string{"kedgr.server": "a"}),
				readyNode("n2", "host-b", map[string]string{"kedgr.server": "b"}),
			}}
			c.Hosts = namedServers{agent: "a", hosts: map[string]Host{"a": holdingRun{fa, "proj-test_data"}, "b": holdingRun{fb, ""}},
				nodes: map[string]string{"n1": "a", "n2": "b"}}
			op, _, err := admit(t, c, context.Background(), runAdmin, runRequest("r1", "true"))
			if err != nil {
				t.Fatal(err)
			}
			if got := waitOperation(t, c, op.ID); got.State != "failed" || got.Err != tc.want {
				t.Errorf("run: %s: %s, want failed: %s", got.State, got.Err, tc.want)
			}
			out, err := c.RunCommand(context.Background(), m, "job", "nightly", "1", manifest.Job{App: "web", Role: "main", Command: []string{"true"}}, jobs.Streams{})
			if err != nil || out.Exit != nil || out.Detail != tc.want {
				t.Errorf("job: %+v, %v, want refused: %s", out, err, tc.want)
			}
			if s, err := c.OpenSession(context.Background(), sessionAdmin, session.Request{Kind: "run", App: "web", Command: []string{"sh"}}); err == nil || err.Error() != tc.want {
				if s != nil {
					s.Close(context.Background()) //nolint:errcheck // The test has already failed on the opened session.
				}
				t.Errorf("session: %v, want %s", err, tc.want)
			}
			if fa.callList() != "" || fb.callList() != "" {
				t.Fatalf("server a %s, server b %s, want nothing created", fa.callList(), fb.callList())
			}
		})
	}
}
