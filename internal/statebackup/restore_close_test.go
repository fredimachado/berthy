package statebackup

import (
	"errors"
	"testing"
)

type restoreCloser struct{ err error }

func (c restoreCloser) Close() error { return c.err }

func TestFinishRestoreReportsCloseFailure(t *testing.T) {
	closeErr := errors.New("close failed")
	primary := errors.New("describe failed")
	for _, tc := range []struct {
		name        string
		prior, want error
	}{
		{"close failure", nil, closeErr},
		{"earlier failure", primary, primary},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := finishRestore(RestoreReport{Path: "state.db"}, tc.prior, restoreCloser{closeErr})
			if !errors.Is(err, tc.want) || report.Path != "" {
				t.Fatalf("got report %+v, error %v; want empty report and %v", report, err, tc.want)
			}
		})
	}
}
