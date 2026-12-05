package fsretry

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestRetryStopsOnceTheCallSucceeds(t *testing.T) {
	checkRetry(t, 3, nil, nil, 4, 7*time.Millisecond)
}

func TestRetryReportsARefusalThatOutlastsTheBudget(t *testing.T) {
	checkRetry(t, 10000, nil, errHeld, 27, 2*time.Second)
}

func TestRetryReturnsOtherErrorsAtOnce(t *testing.T) {
	err := errors.New("other failure")
	checkRetry(t, 0, err, err, 1, 0)
}

var (
	errHeld    = errors.New("file held")
	errRunaway = errors.New("retry exceeded 10000 calls")
)

func checkRetry(t *testing.T, refusals int, result, want error, wantCalls int, wantElapsed time.Duration) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		op := func() error {
			calls++
			switch {
			case calls > 10000:
				return errRunaway
			case calls <= refusals:
				return errHeld
			default:
				return result
			}
		}
		start := time.Now()
		got := retry(op, func(err error) bool { return errors.Is(err, errHeld) })
		elapsed := time.Now().Sub(start)
		if got != want || calls != wantCalls || elapsed != wantElapsed {
			t.Errorf("retry = (%v, %d calls, %s), want (%v, %d calls, %s)",
				got, calls, elapsed, want, wantCalls, wantElapsed)
		}
	})
}
