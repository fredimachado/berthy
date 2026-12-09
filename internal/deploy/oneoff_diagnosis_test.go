package deploy

import (
	"context"
	"errors"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/manifest"
)

// rawDiagnosis is a one-off server whose inspect of a failed container answers diag as it is.
type rawDiagnosis struct {
	*hookEngine
	diag engine.ContainerDiagnosis
}

func (h rawDiagnosis) DiagnoseContainer(context.Context, string) (engine.ContainerDiagnosis, error) {
	return h.diag, nil
}
func (h rawDiagnosis) LogTail(context.Context, string, int, int) (string, bool, error) {
	return "", false, nil
}

// A failed one-off on a registered server is diagnosed through remoteDiagnosis, as a task there is (F4): a state or a
// health outside Docker's sets is stored as "unknown", and a container error that is not a public message as a fixed
// note. On the agent's own server the inspect is stored as Docker gave it.
func TestARemoteOneOffIsDiagnosedLikeARemoteTask(t *testing.T) {
	raw := engine.ContainerDiagnosis{State: "weird", Health: "bogus", Error: "open /srv/private/key: permission denied"}
	for _, tc := range []struct {
		name                string
		place               *manifest.Placement
		state, health, note string
	}{
		{"on registered server b", onServer("b"), "unknown", "unknown", errContainerHidden},
		{"on the agent's server", nil, raw.State, raw.Health, raw.Error},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fb := &hookEngine{exits: []int{2}}
			c, fa, id, p := twoServerHooks(t, rawDiagnosis{fb, raw})
			fb.store, fb.op = fa.store, id
			fa.exits = []int{2}
			c.Hosts = namedServers{agent: "a", hosts: map[string]Host{"a": rawDiagnosis{fa, raw}, "b": rawDiagnosis{fb, raw}}, nodes: map[string]string{"n1": "a", "n2": "b"}}
			a := p.Request.Manifest.Apps["app"]
			a.Placement = tc.place
			a.Hooks.PreDeploy = []manifest.Hook{{Run: []string{"pre"}}}
			p.Request.Manifest.Apps["app"] = a
			_, _, err := c.runPre(context.Background(), id, p)
			var failure *oneOffFailure
			if !errors.As(err, &failure) {
				t.Fatalf("pre hooks: %v, want a diagnosed failure", err)
			}
			if d := failure.diagnostic; d.State != tc.state || d.Health != tc.health || d.Error != tc.note {
				t.Fatalf("diagnostic state %q health %q error %q, want %q %q %q", d.State, d.Health, d.Error, tc.state, tc.health, tc.note)
			}
		})
	}
}
