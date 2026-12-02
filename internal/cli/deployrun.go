package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"berthy/internal/agentclient"
	"berthy/internal/api"
)

// deployRun is the lock a deploy of every app holds across its apps. The agent names the lease in its first admission answer.
type deployRun struct {
	apps  int
	asked bool   // an admission was accepted
	lease string // the run lease; empty when the agent has none (an older agent)
}

// query is the query of the run's next admission: run=N before the first acceptance, lease=ID while the run holds a lease,
// and none when the agent gave no lease, which an older agent does.
func (r *deployRun) query() string {
	switch {
	case !r.asked:
		return "run=" + strconv.Itoa(r.apps)
	case r.lease != "":
		return "lease=" + r.lease
	default:
		return ""
	}
}

// accepted records the lease an accepted admission names. A lease that is malformed, or not the one the run holds, is an error.
func (r *deployRun) accepted(lease string) error {
	if lease != "" && (!api.ValidLease(lease) || (r.lease != "" && lease != r.lease)) {
		return errors.New("invalid run lease")
	}
	r.asked = true
	if r.lease == "" {
		r.lease = lease
	}
	return nil
}

// release ends the run's lease. It is nil when there is no lease to end.
func (r *deployRun) release(ctx context.Context, client *http.Client, target *agentclient.Target) error {
	if r.lease == "" {
		return nil
	}
	payload, err := json.Marshal(api.LockRequest{Lease: r.lease})
	if err != nil {
		return err
	}
	result, err := askAgent(ctx, client, agentURL(target.Base, target.Prefix, "lock/release"), target.Token, "POST", payload)
	if err != nil {
		return err
	}
	if result.Status != http.StatusOK {
		return fmt.Errorf("lock release: HTTP %d", result.Status)
	}
	return nil
}
