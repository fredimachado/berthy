package deploy

import (
	"bytes"
	"context"
	"testing"

	"berthy/internal/state"
)

// The run is execution state: TestDeployRequestWrapperExportsOnlyWireRequest keeps it unexported, and this test keeps it out
// of the request hash and the public request.
func TestAdmissionHashIgnoresRunLease(t *testing.T) {
	req := admissionSample().InRun(state.RunLease{Apps: 2})
	req.DryRun = false
	req.RequestID = "run"
	s := openDurableStore(t)
	op := seedAdmission(t, s, req)
	plain := req.InRun(state.RunLease{})
	c := Controller{Store: s}
	got, created, err := c.Admit(context.Background(), Actor{ID: "admin", Admin: true}, plain)
	if err != nil || created || got.ID != op.ID {
		t.Fatalf("the same request without its run: %s, created %v, error %v, want operation %s", got.ID, created, err, op.ID)
	}
	withRun, err := req.publicRequest()
	if err != nil {
		t.Fatal(err)
	}
	without, err := plain.publicRequest()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(withRun, without) {
		t.Fatalf("public request with a run %s, without %s", withRun, without)
	}
}
