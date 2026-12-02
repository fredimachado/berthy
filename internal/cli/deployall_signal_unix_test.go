//go:build unix

package cli

import (
	"bytes"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Ctrl-C during the second app of a run still ends the run's lease: the release is sent on a context the interrupt does not
// cancel, and the command exits 130.
func TestDeployAllReleasesTheLeaseOnInterrupt(t *testing.T) {
	const childMode = "BERTHY_TEST_DEPLOY_ALL_SIGINT"
	if os.Getenv(childMode) != "1" {
		// The interrupt goes to the whole process, so it is sent in a child test process.
		child := exec.Command(os.Args[0], "-test.run=^TestDeployAllReleasesTheLeaseOnInterrupt$")
		child.Env = append(os.Environ(), childMode+"=1", "TMPDIR="+t.TempDir())
		if output, err := child.CombinedOutput(); err != nil {
			t.Fatalf("interrupt child: %v\n%s", err, output)
		}
		return
	}

	signal.Reset(os.Interrupt)
	agent := &fakeDeployAgent{leases: true}
	atSecond := make(chan struct{}, 1)
	stop := make(chan struct{})
	dir, cfg := deployAllFixtureServing(t, allAppsManifest, func(w http.ResponseWriter, r *http.Request) {
		// The run holds its lease once the first app was admitted. The second app's events wait for the interrupt.
		if strings.HasSuffix(r.URL.Path, "/operations/op-redis/events") {
			select {
			case atSecond <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-stop:
			}
			return
		}
		agent.serve(w, r)
	})
	t.Cleanup(func() { close(stop) }) // runs before the server closes

	var out, errs bytes.Buffer
	code := -1
	done := make(chan struct{})
	go func() {
		defer close(done)
		code = Run([]string{"deploy", "-e", "dev", "--config", cfg, "--manifest-dir", dir, "--version", "api=v1.0.2"}, &out, &errs)
	}()
	// Failure-only watchdogs: the events request and the command's end are the events the test waits for.
	select {
	case <-atSecond:
	case <-done:
		t.Fatalf("deploy ended %d before the second app's events: %s", code, errs.String())
	case <-time.After(2 * time.Minute):
		t.Fatal("the second app's events were never read")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Minute):
		t.Fatal("deploy did not end after the interrupt")
	}
	if code != 130 {
		t.Fatalf("exit %d, want 130: %s", code, errs.String())
	}
	if got := strings.Join(agent.apps(), ","); got != "postgres,redis" {
		t.Fatalf("deployed %s, want the run to stop at redis", got)
	}
	bodies, after := agent.releaseLog()
	if len(bodies) != 1 || bodies[0] != `{"dry_run":false,"message":"","lease":"`+fakeLease+`"}` || after[0] != 2 {
		t.Fatalf("releases %q after %v deploy requests, want one release of the lease after 2", bodies, after)
	}
}
