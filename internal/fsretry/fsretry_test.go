package fsretry

import (
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

func TestRetryStopsOnceTheCallSucceeds(t *testing.T) {
	checkRetry(t, 3, nil, isHeld, 4, 7*time.Millisecond)
}

func TestRetryReportsARefusalThatOutlastsTheBudget(t *testing.T) {
	checkRetry(t, 10000, nil, isHeld, 27, 2*time.Second)
}

func TestRetryReturnsOtherErrorsAtOnce(t *testing.T) {
	err := errors.New("other failure")
	checkRetry(t, 0, err, isHeld, 1, 0)
}

var (
	errHeld    = errors.New("file held")
	errRunaway = errors.New("retry exceeded 10000 calls")
)

func isHeld(err error) bool {
	return errors.Is(err, errHeld)
}

func checkRetry(t *testing.T, refusals int, result error, isRefused func(error) bool, wantCalls int, wantElapsed time.Duration) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		var lastErr error
		op := func() error {
			calls++
			switch {
			case calls > 10000:
				lastErr = errRunaway
			case calls <= refusals:
				lastErr = fmt.Errorf("attempt %d: %w", calls, errHeld)
			default:
				lastErr = result
			}
			return lastErr
		}
		start := time.Now()
		got := retry(op, isRefused)
		elapsed := time.Since(start)
		if got != lastErr || calls != wantCalls || elapsed != wantElapsed {
			t.Errorf("retry = (%v, %d calls, %s), want (%v, %d calls, %s)",
				got, calls, elapsed, lastErr, wantCalls, wantElapsed)
		}
	})
}
