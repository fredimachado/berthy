package deploy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"berthy/internal/manifest"
)

// readinessPause is the time between two readiness requests.
const readinessPause = time.Second

// readinessFailure is a role that was not ready within its budget. Its Error is the public reason: fixed text, the role name
// (an identifier the manifest checked) and numbers only. It never holds the path, a body or a helper detail.
type readinessFailure struct {
	role      string
	port      int
	want, got int // got 0: no status was seen
	// unavailable: the last observation could not run, nothing was observed before the deadline, or there is no Reacher.
	unavailable bool
}

func (e *readinessFailure) Error() string {
	role := printable(e.role, 64)
	switch {
	case e.unavailable:
		return fmt.Sprintf("role %s: readiness could not be checked on the network", role)
	case e.got > 0:
		return fmt.Sprintf("role %s: not ready: HTTP %d, want %d", role, e.got, e.want)
	}
	return fmt.Sprintf("role %s: not ready: port %d did not answer HTTP", role, e.port)
}

// classify records one answer of a Reacher's Get as the last observation.
func (e *readinessFailure) classify(err error) {
	var wrong *WrongStatus
	switch {
	case errors.Is(err, ErrReachUnavailable):
		e.unavailable, e.got = true, 0
	case errors.As(err, &wrong):
		e.unavailable, e.got = false, wrong.Got
	default:
		e.unavailable, e.got = false, 0
	}
}

// waitReady asks r until the role answers policy.Status, policy.Timeout passes, or ctx ends, pause apart. It returns nil or a
// *readinessFailure that holds the last answer completed before the deadline, or, when none completed, the one that came
// after it. A result returned after ctx ended, including nil, is late and never means ready. A cancel arrives as ctx's end;
// the caller tells it apart with cancelledBy.
func waitReady(ctx context.Context, r Reacher, network, role, service string, port int, policy manifest.ReadinessPolicy, pause time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, policy.Timeout) // the parent carries the deploy deadline
	defer cancel()
	last := &readinessFailure{role: role, port: port, want: policy.Status, unavailable: true}
	if r == nil {
		return last
	}
	observed := false
	for {
		err := r.Get(ctx, network, service, port, policy.Path, policy.Status)
		// Checked before a nil is accepted: anything that returns after the budget ended is late.
		late := ctx.Err() != nil
		if late {
			if !observed && err != nil {
				last.classify(err)
			}
			return last
		}
		if err == nil {
			return nil
		}
		last.classify(err)
		observed = true
		select {
		case <-ctx.Done():
			return last
		case <-time.After(pause):
		}
	}
}
