package cli

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"kedgr/internal/scope"
	"kedgr/internal/setup"
	"kedgr/internal/setup/setuptest"
)

func cleanupContainer(i int, name, status string) setuptest.Container {
	return setuptest.Container{
		ID: fmt.Sprintf("%064x", i), Name: "/" + name, Status: status,
		Labels: map[string]string{scope.LabelProject: "shop", scope.LabelEnvironment: "dev", "kedgr.oneoff": "post_hook"},
	}
}

func seedLeftovers(h *cleanupHarness) {
	h.srv.Containers = []setuptest.Container{cleanupContainer(1, "hook-a", "exited"), cleanupContainer(2, "hook-b", "created")}
	seedCleanupDirectories(h)
}

func containerStep(r migrateReport) setup.StepResult {
	for _, step := range r.Steps {
		if step.Step == "containers" {
			return step
		}
	}
	return setup.StepResult{}
}

func TestCleanupRemovesStoppedOneOffs(t *testing.T) {
	for _, last := range []bool{false, true} {
		t.Run(fmt.Sprintf("last=%v", last), func(t *testing.T) {
			h := newCleanupHarness(t, last)
			seedLeftovers(h)
			running := cleanupContainer(3, "hook-running", "running")
			foreign := cleanupContainer(4, "peer-hook", "exited")
			foreign.Labels[scope.LabelProject] = "peer"
			ordinary := cleanupContainer(5, "ordinary", "exited")
			ordinary.Labels["kedgr.oneoff"] = ""
			kept := []setuptest.Container{running, foreign, ordinary}
			h.srv.Containers = append(h.srv.Containers, kept...)
			code, r := h.run()
			step := containerStep(r)
			want := "removed 2 stopped one-off containers of shop/dev: hook-a, hook-b; kept 1 one-off container that is not stopped: hook-running"
			if code != 0 || step.Status != setup.StatusChanged || step.Detail != want || !reflect.DeepEqual(h.srv.Containers, kept) {
				t.Fatalf("exit %d, step %+v, containers %+v, failure %s", code, step, h.srv.Containers, failure(r))
			}
			h.converged(last)
		})
	}
}

func TestCleanupDryRunNamesOneOffs(t *testing.T) {
	h := newCleanupHarness(t, true)
	seedLeftovers(h)
	code, r := h.run("--dry-run")
	step := containerStep(r)
	if code != 0 || step.Status != setup.StatusWouldChange || step.Detail != "would remove 2 stopped one-off containers of shop/dev: hook-a, hook-b" ||
		len(h.srv.Containers) != 2 || len(h.srv.Mutations) != 0 {
		t.Fatalf("exit %d, step %+v, containers %+v, mutations %q", code, step, h.srv.Containers, h.srv.Mutations)
	}
}

func TestCleanupRefusedMoveKeepsOneOffs(t *testing.T) {
	h := newCleanupHarness(t, false)
	seedLeftovers(h)
	h.agent.locked(func() { h.agent.row.Completed = false })
	code, r := h.run()
	if code != 1 || failure(r) != "check: "+setup.ErrMoveNotFinished.Error() || containerStep(r).Step != "" ||
		len(h.srv.Containers) != 2 || len(h.srv.Mutations) != 0 {
		t.Fatalf("exit %d, report %+v, containers %+v, mutations %q", code, r, h.srv.Containers, h.srv.Mutations)
	}
	h.agent.locked(func() { h.agent.row.Completed = true })
	if code, r := h.run(); code != 0 || len(h.srv.Containers) != 0 {
		t.Fatalf("after completion: exit %d, %s, containers %+v", code, failure(r), h.srv.Containers)
	}
}

func TestCleanupClearedSourceNeedsTokenBeforeOneOffs(t *testing.T) {
	for _, last := range []bool{false, true} {
		t.Run(fmt.Sprintf("last=%v", last), func(t *testing.T) {
			h := newCleanupHarness(t, last)
			h.agent.drop, h.agent.dropAfter = "POST handoff/purge", true
			if code, r := h.run(); code != 1 || r.StoppedAt != "purge" {
				t.Fatalf("lost purge answer: exit %d, %s", code, failure(r))
			}
			seedLeftovers(h)
			t.Setenv("CLEANUP_TOKEN", "")
			code, out, errout := h.runText("--json")
			var r migrateReport
			if err := json.Unmarshal([]byte(out), &r); err != nil {
				t.Fatal(err)
			}
			if code != 1 || failure(r) != "check: "+cleanupNeedsToken || r.StoppedAt != "check" ||
				strings.Contains(out+errout, "hook-a") || strings.Contains(out+errout, "hook-b") ||
				len(h.srv.Containers) != 2 || len(h.srv.Mutations) != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q, containers %+v, mutations %q", code, out, errout, h.srv.Containers, h.srv.Mutations)
			}
		})
	}
}

func TestCleanupRedactsTheTokenInOneOffNames(t *testing.T) {
	for _, last := range []bool{false, true} {
		for _, cleared := range []bool{false, true} {
			for _, asJSON := range []bool{false, true} {
				t.Run(fmt.Sprintf("last=%v cleared=%v json=%v", last, cleared, asJSON), func(t *testing.T) {
					h := newCleanupHarness(t, last)
					if cleared {
						h.agent.drop, h.agent.dropAfter = "POST handoff/purge", true
						if code, r := h.run(); code != 1 || r.StoppedAt != "purge" {
							t.Fatalf("lost purge answer: exit %d, %s", code, failure(r))
						}
					}
					h.srv.Containers = []setuptest.Container{cleanupContainer(1, "kedgr-post_hook-secret-token-1", "exited")}
					var args []string
					if asJSON {
						args = []string{"--json"}
					}
					code, out, errout := h.runText(args...)
					if code != 0 || len(h.srv.Containers) != 0 || !strings.Contains(out+errout, "removed 1 stopped one-off container") {
						t.Fatalf("exit %d, stdout %q, stderr %q, remaining %d", code, out, errout, len(h.srv.Containers))
					}
				})
			}
		}
	}
}

func TestCleanupRemovesManyOneOffs(t *testing.T) {
	h := newCleanupHarness(t, true)
	for i := 1; i <= 600; i++ {
		h.srv.Containers = append(h.srv.Containers, cleanupContainer(i, fmt.Sprintf("hook-%d", i), "exited"))
	}
	code, r := h.run()
	if code != 0 || len(h.srv.Containers) != 0 {
		t.Fatalf("exit %d, %s, %d containers remain", code, failure(r), len(h.srv.Containers))
	}
}

func TestCleanupReportsAPartialRemoval(t *testing.T) {
	h := newCleanupHarness(t, true)
	seedLeftovers(h)
	h.srv.RefuseRemove = map[string]bool{h.srv.Containers[1].ID: true}
	code, r := h.run()
	want := "containers: removed 1 stopped one-off container of shop/dev: hook-a; could not remove 1: hook-b: run kedgr migrate --cleanup again"
	if code != 1 || failure(r) != want || len(h.srv.Containers) != 1 || h.srv.Containers[0].Name != "/hook-b" {
		t.Fatalf("exit %d, failure %q, remaining %+v", code, failure(r), h.srv.Containers)
	}
	h.srv.RefuseRemove = nil
	code, r = h.run()
	if code != 0 || containerStep(r).Detail != "removed 1 stopped one-off container of shop/dev: hook-b" || len(h.srv.Containers) != 0 {
		t.Fatalf("retry: exit %d, step %+v, remaining %+v", code, containerStep(r), h.srv.Containers)
	}
	h.converged(true)
}

func TestCleanupKeepsOneOffStartedAfterInspect(t *testing.T) {
	h := newCleanupHarness(t, true)
	seedLeftovers(h)
	h.srv.Locked(func(s *setuptest.Server) { s.StartOnRemove = s.Containers[1].ID })

	code, r := h.run()
	want := "containers: removed 1 stopped one-off container of shop/dev: hook-a; could not remove 1: hook-b: run kedgr migrate --cleanup again"
	if code != 1 || failure(r) != want {
		t.Fatalf("exit %d, failure %q, want exit 1 and %q", code, failure(r), want)
	}
	h.srv.Locked(func(s *setuptest.Server) {
		if len(s.Containers) != 1 || s.Containers[0].Name != "/hook-b" || s.Containers[0].Status != "running" {
			t.Fatalf("remaining containers %+v, want only the running hook-b", s.Containers)
		}
	})
}
