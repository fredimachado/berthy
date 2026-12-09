package cli

import (
	"fmt"
	"slices"
	"testing"

	"kedgr/internal/setup"
	"kedgr/internal/setup/setuptest"
)

const cleanupProjectDir = "/var/lib/kedgr/environments/shop"
const cleanupEnvDir = cleanupProjectDir + "/dev"

func seedCleanupDirectories(h *cleanupHarness) {
	h.srv.Locked(func(s *setuptest.Server) { s.Dirs = map[string]bool{cleanupProjectDir: true, cleanupEnvDir: true} })
}

func TestCleanupRemovesEmptyDirectories(t *testing.T) {
	for _, last := range []bool{false, true} {
		for _, peer := range []bool{false, true} {
			t.Run(fmt.Sprintf("last=%v peer=%v", last, peer), func(t *testing.T) {
				h := newCleanupHarness(t, last)
				seedCleanupDirectories(h)
				h.srv.Locked(func(s *setuptest.Server) { s.ProjectPeer = peer })
				code, r := h.run()
				i := slices.IndexFunc(r.Steps, func(s setup.StepResult) bool { return s.Step == "directories" })
				if code != 0 || i < 1 || r.Steps[i-1].Step != "state" {
					t.Fatalf("exit %d, missing directories after state, steps %+v", code, r.Steps)
				}
				want := "removed " + cleanupEnvDir + " and " + cleanupProjectDir
				if peer {
					want = "removed " + cleanupEnvDir + "; kept " + cleanupProjectDir + " because it is not empty"
				}
				if step := r.Steps[i]; step.Status != setup.StatusChanged || step.Detail != want {
					t.Fatalf("directories step %+v, want changed %q", step, want)
				}
				h.srv.Locked(func(s *setuptest.Server) {
					if s.Dirs[cleanupEnvDir] || s.Dirs[cleanupProjectDir] != peer {
						t.Fatalf("directories left %v, peer %v", s.Dirs, peer)
					}
				})
				h.converged(last)
			})
		}
	}
}
