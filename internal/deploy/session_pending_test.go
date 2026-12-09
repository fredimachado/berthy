package deploy

import (
	"context"
	"testing"
	"time"

	"kedgr/internal/engine"
	"kedgr/internal/session"
)

// hangingExec is an exec session whose start waits on a server that never answers: it returns only when its context ends,
// or when the test releases it.
type hangingExec struct {
	*execSessionFake
	started chan struct{}
	release chan struct{}
}

func (f *hangingExec) StartExecSession(ctx context.Context, _ string, _ []string, _ bool) (*engine.Stream, string, error) {
	f.started <- struct{}{}
	select {
	case <-ctx.Done():
		return nil, "", ctx.Err()
	case <-f.release:
		return nil, "", context.Canceled
	}
}

// hangingFixture is execSessionFixture whose exec start hangs. Cleanup releases the start, whatever the test saw.
func hangingFixture(t *testing.T) (*Controller, *hangingExec) {
	t.Helper()
	c, f := execSessionFixture(t)
	h := &hangingExec{execSessionFake: f, started: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(func() { close(h.release) })
	c.Engine, c.Hosts = h, hostOf(h)
	return c, h
}

// openInBackground opens an exec session of app and answers its error once OpenSession returns.
func openInBackground(ctx context.Context, c *Controller) <-chan error {
	done := make(chan error, 1)
	go func() {
		s, err := c.OpenSession(ctx, sessionAdmin, session.Request{Kind: "exec", App: "app", Command: []string{"sh"}})
		if s != nil {
			s.Close(context.Background()) //nolint:errcheck // The open's result is what the test reads.
		}
		done <- err
	}()
	return done
}

// waitFor fails the test unless ch answers within a minute, a failure-only watchdog.
func waitFor[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(time.Minute):
		t.Fatalf("%s did not happen within a minute", what)
	}
	var zero T
	return zero
}

// A session whose start waits on a server that never answers can still be ended while it opens: by the request that
// opens it, and by the agent's shutdown. Either gives back its slot.
func TestAPendingSessionOpenCanBeEnded(t *testing.T) {
	t.Run("the request ends", func(t *testing.T) {
		c, h := hangingFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := openInBackground(ctx, c)
		waitFor(t, h.started, "the exec start")
		cancel()
		if err := waitFor(t, done, "the end of the open"); err == nil {
			t.Fatal("the open succeeded")
		}
		if used := c.sessions.used; used != 0 {
			t.Errorf("%d session slots are taken, want none", used)
		}
	})
	t.Run("the agent stops", func(t *testing.T) {
		c, h := hangingFixture(t)
		finished := c.TrackSession()
		done := openInBackground(context.Background(), c)
		waitFor(t, h.started, "the exec start")
		closed := make(chan struct{})
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			c.CloseSessions(ctx)
			close(closed)
		}()
		if err := waitFor(t, done, "the end of the open"); err == nil {
			t.Fatal("the open succeeded")
		}
		finished()
		waitFor(t, closed, "CloseSessions")
		if used := c.sessions.used; used != 0 {
			t.Errorf("%d session slots are taken, want none", used)
		}
	})
}
