package deploy

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"berthy/internal/manifest"
)

var webReadiness = manifest.ReadinessPolicy{Path: "/healthz", Status: 200, Timeout: 5 * time.Second}

// waitReadyResult runs waitReady for role web of service demo-web on port 8080 inside a synctest bubble, and returns its
// error and how long it took. A watchdog fails the test if it never returns.
func waitReadyResult(t *testing.T, ctx context.Context, r Reacher, policy manifest.ReadinessPolicy) (error, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	start := time.Now()
	done, exited := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(exited)
		done <- waitReady(ctx, r, "lab-net", "web", "demo-web", 8080, policy, time.Second)
	}()
	defer func() { cancel(); <-exited }()
	select {
	case err := <-done:
		return err, time.Since(start)
	case <-time.After(time.Hour):
		t.Fatal("waitReady did not return")
		return nil, 0
	}
}

// answers returns a get that gives the n-th call answer(n, ctx), counting from 1, and a pointer to the count.
func answers(answer func(n int, ctx context.Context) error) (func(context.Context, string, int) error, *int) {
	calls := 0
	return func(ctx context.Context, _ string, _ int) error {
		calls++
		return answer(calls, ctx)
	}, &calls
}

func unavailable() error { return fmt.Errorf("%w: helper not running", ErrReachUnavailable) }

func requireNotReady(t *testing.T, err error, reason string) {
	t.Helper()
	var failure *readinessFailure
	if !errors.As(err, &failure) || err.Error() != reason {
		t.Fatalf("err %v, want readiness failure %q", err, reason)
	}
}

func TestReadinessRetriesUntilTheRoleAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		get, calls := answers(func(n int, _ context.Context) error {
			if n < 3 {
				return &WrongStatus{Got: 503}
			}
			return nil
		})
		err, took := waitReadyResult(t, context.Background(), &fakeReacher{get: get}, webReadiness)
		if err != nil || took != 2*time.Second || *calls != 3 {
			t.Fatalf("err %v after %v and %d calls, want nil after 2 pauses and 3 calls", err, took, *calls)
		}
	})
}

func TestReadinessGivesUpAtItsTimeoutWithTheLastAnswer(t *testing.T) {
	t.Run("last completed answer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			// Calls at 0s..3s complete; the one at 4s is still waiting for the helper when the 5s budget ends.
			get, _ := answers(func(n int, ctx context.Context) error {
				switch {
				case n == 1:
					return &WrongStatus{Got: 503}
				case n < 5:
					return &WrongStatus{Got: 404}
				}
				<-ctx.Done()
				return unavailable()
			})
			err, took := waitReadyResult(t, context.Background(), &fakeReacher{get: get}, webReadiness)
			requireNotReady(t, err, "role web: not ready: HTTP 404, want 200")
			if took != 5*time.Second {
				t.Fatalf("gave up after %v, want 5s", took)
			}
		})
	})
	t.Run("late first answer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			// Nothing completed before the budget ended, so the answer that came after it is the only one there is.
			get, _ := answers(func(_ int, ctx context.Context) error {
				<-ctx.Done()
				return &WrongStatus{Got: 404}
			})
			err, took := waitReadyResult(t, context.Background(), &fakeReacher{get: get}, webReadiness)
			requireNotReady(t, err, "role web: not ready: HTTP 404, want 200")
			if took != 5*time.Second {
				t.Fatalf("gave up after %v, want 5s", took)
			}
		})
	})
}

func TestReadinessNeverCountsAnUnavailableHelper(t *testing.T) {
	const reason = "role web: readiness could not be checked on the network"
	t.Run("always unavailable", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			get, _ := answers(func(int, context.Context) error { return unavailable() })
			err, took := waitReadyResult(t, context.Background(), &fakeReacher{get: get}, webReadiness)
			requireNotReady(t, err, reason)
			if took != 5*time.Second {
				t.Fatalf("gave up after %v, want 5s", took)
			}
		})
	})
	t.Run("no reacher", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			err, took := waitReadyResult(t, context.Background(), nil, webReadiness)
			requireNotReady(t, err, reason)
			if took != 0 {
				t.Fatalf("gave up after %v, want at once", took)
			}
		})
	})
	t.Run("helper still starting", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			get, _ := answers(func(_ int, ctx context.Context) error {
				<-ctx.Done()
				return unavailable()
			})
			err, took := waitReadyResult(t, context.Background(), &fakeReacher{get: get}, webReadiness)
			requireNotReady(t, err, reason)
			if took != 5*time.Second {
				t.Fatalf("gave up after %v, want 5s", took)
			}
		})
	})
}

func TestReadinessStopsAtTheDeployDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		get, _ := answers(func(int, context.Context) error { return errors.New("connection refused") })
		policy := webReadiness
		policy.Timeout = 30 * time.Second
		err, took := waitReadyResult(t, ctx, &fakeReacher{get: get}, policy)
		requireNotReady(t, err, "role web: not ready: port 8080 did not answer HTTP")
		if took != 10*time.Second {
			t.Fatalf("gave up after %v, want the deploy deadline at 10s", took)
		}
	})
}

func TestReadinessNeverCountsALateSuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		get, calls := answers(func(n int, ctx context.Context) error {
			if n == 1 {
				return &WrongStatus{Got: 404}
			}
			<-ctx.Done()
			return nil
		})
		err, took := waitReadyResult(t, context.Background(), &fakeReacher{get: get}, webReadiness)
		requireNotReady(t, err, "role web: not ready: HTTP 404, want 200")
		var failure *readinessFailure
		if errors.As(err, &failure) && failure.got != 404 {
			t.Fatalf("got %d, want 404", failure.got)
		}
		if took != 5*time.Second || *calls != 2 {
			t.Fatalf("gave up after %v and %d calls, want 5s and 2 calls", took, *calls)
		}
	})
}
