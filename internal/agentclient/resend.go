package agentclient

import (
	"context"
	"errors"
	"time"
)

// ChangeSends is how many times a change is sent when its answer is lost: the first send and two resends.
const ChangeSends = 3

// LostAnswerError is the transport error of the last send of a change whose every answer was lost. The agent may have admitted
// the change under RequestID.
type LostAnswerError struct {
	RequestID string
	Err       error
}

func (e *LostAnswerError) Error() string { return e.Err.Error() }
func (e *LostAnswerError) Unwrap() error { return e.Err }

// SendChange calls send, which sends one change carrying requestID, and calls it again after a transport error, ChangeSends
// times in all, waiting RetryBackoff(n) before resend n. Each call must send the same bytes, so the agent answers the operation
// it admitted for requestID instead of starting another. An answer (any status), ErrInvalidResponse, or the end of ctx stops it
// at once and returns that send's result and error as they are. An empty requestID sends once. A first send whose failure shows
// it cannot have reached the agent (not mayHaveReached) admitted nothing, so it is returned as it is; once a send may have
// reached the agent, a later one that cannot connect does not change that, and the resends go on.
func SendChange(ctx context.Context, requestID string, send func() (Result, error)) (Result, error) {
	reached := false
	for n := 1; ; n++ {
		r, err := send()
		if err == nil || requestID == "" || errors.Is(err, ErrInvalidResponse) || ctx.Err() != nil {
			return r, err
		}
		reached = reached || mayHaveReached(err)
		if !reached {
			return r, err
		}
		if n == ChangeSends {
			return Result{}, &LostAnswerError{RequestID: requestID, Err: err}
		}
		select {
		case <-ctx.Done():
			return Result{}, err
		case <-time.After(RetryBackoff(n)):
		}
	}
}
